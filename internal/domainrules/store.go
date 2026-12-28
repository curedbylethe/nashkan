package domainrules

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type Store struct {
	Path string
	// CreateDir reads a missing parent directory as an empty rule set, and
	// lets Update create that directory for this user only.
	CreateDir bool
}

type Entry struct {
	Host    string
	Enabled bool
}

type Operation string

type UpdateResult struct {
	Host    string
	Changed bool
	Digest  string
}

const (
	Add     Operation = "add"
	Remove  Operation = "remove"
	Enable  Operation = "enable"
	Disable Operation = "disable"
)

func (s Store) List() ([]Entry, error) {
	path, err := ResolvePath(s.Path)
	if s.CreateDir && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve rules path %q: %w", s.Path, err)
	}
	s.Path = path
	rules, err := s.read()
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(rules))
	for host, enabled := range rules {
		entries = append(entries, Entry{Host: host, Enabled: enabled})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Host < entries[j].Host })
	return entries, nil
}

func ResolvePath(path string) (string, error) {
	if path != "" && !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Anchor without cleaning so an intervening symlink is resolved before any "..".
		path = wd + string(filepath.Separator) + path
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}

	// A new rules file has no leaf to resolve yet. Split without cleaning
	// the parent so an intervening symlink is resolved before any "..".
	parent, name := filepath.Split(path)
	if parent == "" {
		parent = "."
	}
	resolved, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, name), nil
}

func (s Store) read() (map[string]bool, error) {
	rules, err := Read(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		// Treat an absent file in an existing directory as an empty rule set.
		if info, dirErr := os.Stat(filepath.Dir(s.Path)); dirErr == nil && info.IsDir() {
			return make(map[string]bool), nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("load %q: %w", s.Path, err)
	}
	return rules, nil
}

// Update holds a separate lock across the read and atomic replacement. Keeping
// the lock file in place lets concurrent processes lock the same inode.
func (s Store) Update(operation Operation, input string) (UpdateResult, error) {
	host, err := NormalizeHost(input)
	if err != nil {
		return UpdateResult{}, fmt.Errorf("invalid hostname %q: %w (enter a name such as example.com without a scheme, port, or path)", input, err)
	}
	result := UpdateResult{Host: host}

	if s.CreateDir {
		if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
			return result, fmt.Errorf("create rules directory: %w", err)
		}
	}
	path, err := ResolvePath(s.Path)
	if err != nil {
		return result, fmt.Errorf("resolve rules path %q: %w", s.Path, err)
	}
	s.Path = path

	if _, err := regularFileMode(s.Path); err != nil {
		return result, err
	}

	lockPath := filepath.Join(filepath.Dir(s.Path), "."+filepath.Base(s.Path)+".lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return result, fmt.Errorf("open rules lock: %w", err)
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return result, fmt.Errorf("lock rules: %w", err)
	}

	mode, err := regularFileMode(s.Path)
	if err != nil {
		return result, err
	}

	rules, err := s.read()
	if err != nil {
		return result, err
	}
	enabled, exists := rules[host]
	if site, found := strings.CutPrefix(host, "www."); found && operation == Add && !exists {
		if _, err := NormalizeHost(site); err == nil {
			host, result.Host = site, site
			_, exists = rules[host]
		}
	}
	switch operation {
	case Add:
		if exists {
			return result, fmt.Errorf("%q is already saved; use enable or disable to change its state", host)
		}
		rules[host] = true
	case Enable, Disable, Remove:
		if !exists {
			return result, fmt.Errorf("%q is not saved; add it first or list saved domains", host)
		}
		if operation == Remove {
			delete(rules, host)
		} else {
			wantEnabled := operation == Enable
			if enabled == wantEnabled {
				result.Digest = Digest(rules)
				return result, nil
			}
			rules[host] = wantEnabled
		}
	default:
		return result, fmt.Errorf("unknown rules operation %q", operation)
	}
	if err := s.save(rules, mode); err != nil {
		return result, fmt.Errorf("save %q: %w", s.Path, err)
	}
	result.Changed = true
	result.Digest = Digest(rules)
	return result, nil
}

// Create saves an empty rule set unless the file exists.
func (s Store) Create() error {
	// Existing rules can be served from a read-only directory.
	if _, err := os.Stat(s.Path); err == nil {
		return nil
	}
	if s.CreateDir {
		if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
			return fmt.Errorf("create rules directory: %w", err)
		}
	}
	path, err := ResolvePath(s.Path)
	if err != nil {
		return fmt.Errorf("resolve rules path %q: %w", s.Path, err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".nashkan-rules-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.WriteString("{}\n"); err != nil {
		return err
	}
	// A link never replaces rules that another process saved first.
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func regularFileMode(path string) (os.FileMode, error) {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return 0, fmt.Errorf("%q must be a regular file; pass the actual rules file path", path)
		}
		return info.Mode().Perm(), nil
	case errors.Is(err, os.ErrNotExist):
		return 0600, nil
	default:
		return 0, fmt.Errorf("inspect rules: %w", err)
	}
}

func (s Store) save(rules map[string]bool, mode os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(s.Path), ".nashkan-rules-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(rules); err != nil {
		return err
	}
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), s.Path)
}
