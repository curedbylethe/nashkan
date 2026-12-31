package domainrules

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"sort"
	"strings"
	"syscall"
)

var ErrRulesTooLarge = errors.New("rules exceed the read limit")

func Read(path string) (map[string]bool, error) {
	return read(path, 0)
}

// ReadLimited applies the normal validation within the caller's diagnostic budget.
func ReadLimited(path string, limit int64) (map[string]bool, error) {
	return read(path, limit)
}

func read(path string, limit int64) (map[string]bool, error) {
	// A rules path may be replaced by a FIFO before it is opened.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q must be a regular file", path)
	}
	var reader io.Reader = file
	if limit > 0 {
		reader = io.LimitReader(file, limit+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if limit > 0 && int64(len(data)) > limit {
		return nil, ErrRulesTooLarge
	}
	var raw map[string]*bool
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("read rules: %w", err)
	}
	if raw == nil {
		return nil, fmt.Errorf("rules must be a JSON object")
	}
	rules := make(map[string]bool, len(raw))
	for key, enabled := range raw {
		host, err := NormalizeHost(key)
		if err != nil {
			return nil, fmt.Errorf("invalid rule %q: %w", key, err)
		}
		if enabled == nil {
			return nil, fmt.Errorf("rule %q needs true or false", key)
		}
		if _, exists := rules[host]; exists {
			return nil, fmt.Errorf("duplicate hostname %q", host)
		}
		rules[host] = *enabled
	}
	return rules, nil
}

func NormalizeHost(value string) (string, error) {
	host := strings.ToLower(strings.TrimSuffix(value, "."))
	_, ipErr := netip.ParseAddr(host)
	if len(host) > 253 || !strings.Contains(host, ".") || ipErr == nil {
		return "", fmt.Errorf("expected a DNS hostname")
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("invalid DNS label")
		}
		for _, character := range label {
			if !(character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-') {
				return "", fmt.Errorf("use ASCII DNS labels (Punycode for internationalized names)")
			}
		}
	}
	return host, nil
}

// Digest returns a canonical SHA-256 hex digest for a normalized rule map.
func Digest(rules map[string]bool) string {
	keys := make([]string, 0, len(rules))
	for host := range rules {
		keys = append(keys, host)
	}
	sort.Strings(keys)
	hash := sha256.New()
	for _, host := range keys {
		fmt.Fprintf(hash, "%s=%t\n", host, rules[host])
	}
	return hex.EncodeToString(hash.Sum(nil))
}
