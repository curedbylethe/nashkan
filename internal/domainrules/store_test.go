package domainrules

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConcurrentAdds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	const count = 12
	errors := make(chan error, count)
	for index := range count {
		go func() {
			writer := Store{Path: path}
			_, _, err := writer.Update(Add, fmt.Sprintf("host%d.example", index))
			errors <- err
		}()
	}
	for range count {
		if err := <-errors; err != nil {
			t.Error(err)
		}
	}
	entries, err := (Store{Path: path}).List()
	if err != nil || len(entries) != count {
		t.Fatalf("saved %d rules, err = %v", len(entries), err)
	}
}

func TestInvalidFileIsPreserved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	raw := `{"a.example":null}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	_, changed, err := (Store{Path: path}).Update(Add, "b.example")
	if err == nil || changed {
		t.Fatalf("invalid file: changed = %v, err = %v", changed, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != raw {
		t.Fatalf("rules = %q, err = %v", got, err)
	}
}

func TestPathAliasesUseTheSameLock(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	sub := filepath.Join(real, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(real, "rules.json")
	// Preserve the traversal through the symlink before ".." is resolved.
	alias := Store{Path: link + "/../rules.json"}
	if _, _, err := alias.Update(Add, "alias.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(real, ".rules.json.lock")); err != nil {
		t.Fatalf("alias did not use the canonical lock: %v", err)
	}

	leaf := filepath.Join(root, "linked-rules.json")
	if err := os.Symlink(path, leaf); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (Store{Path: leaf}).Update(Add, "linked.example"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(leaf); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("rule file symlink was replaced or lost: %v, %v", info, err)
	}
	entries, err := (Store{Path: path}).List()
	if err != nil || len(entries) != 2 {
		t.Fatalf("canonical store sees %v, err = %v", entries, err)
	}
}

func TestNonRegularPathDoesNotCreateLock(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "targetdir")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	_, _, err := (Store{Path: dir}).Update(Add, "a.example")
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("directory target error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".targetdir.lock")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("directory target lock stat err = %v, want ErrNotExist", statErr)
	}

	dangling := filepath.Join(root, "dangling.json")
	if err := os.Symlink(filepath.Join(root, "missing.json"), dangling); err != nil {
		t.Fatal(err)
	}
	_, _, err = (Store{Path: dangling}).Update(Add, "a.example")
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("dangling symlink error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".dangling.json.lock")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("dangling symlink lock stat err = %v, want ErrNotExist", statErr)
	}

	_, _, err = (Store{Path: "/"}).Update(Add, "a.example")
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("root directory error = %v", err)
	}
}
