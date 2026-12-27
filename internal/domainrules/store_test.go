package domainrules

import (
	"errors"
	"fmt"
	"maps"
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
			_, err := writer.Update(Add, fmt.Sprintf("host%d.example", index))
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
	res, err := (Store{Path: path}).Update(Add, "b.example")
	if err == nil || res.Changed {
		t.Fatalf("invalid file: changed = %v, err = %v", res.Changed, err)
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
	if _, err := alias.Update(Add, "alias.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(real, ".rules.json.lock")); err != nil {
		t.Fatalf("alias did not use the canonical lock: %v", err)
	}

	leaf := filepath.Join(root, "linked-rules.json")
	if err := os.Symlink(path, leaf); err != nil {
		t.Fatal(err)
	}
	if _, err := (Store{Path: leaf}).Update(Add, "linked.example"); err != nil {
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
	_, err := (Store{Path: dir}).Update(Add, "a.example")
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
	_, err = (Store{Path: dangling}).Update(Add, "a.example")
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("dangling symlink error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".dangling.json.lock")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("dangling symlink lock stat err = %v, want ErrNotExist", statErr)
	}

	_, err = (Store{Path: "/"}).Update(Add, "a.example")
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("root directory error = %v", err)
	}
}

func TestDigestAndUpdateResult(t *testing.T) {
	if Digest(nil) != Digest(map[string]bool{}) {
		t.Fatalf("nil and empty digests differ: %s vs %s", Digest(nil), Digest(map[string]bool{}))
	}
	if Digest(map[string]bool{"a.example": true, "b.example": false}) != Digest(map[string]bool{"b.example": false, "a.example": true}) {
		t.Fatal("digest depended on map construction order")
	}

	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.json")
	pathB := filepath.Join(dir, "b.json")
	if err := os.WriteFile(pathA, []byte(`{"B.EXAMPLE.":false,"a.example":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathB, []byte("{\n  \"a.example\": true,\n  \"b.example\": false\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rulesA, err := Read(pathA)
	if err != nil {
		t.Fatal(err)
	}
	rulesB, err := Read(pathB)
	if err != nil {
		t.Fatal(err)
	}
	if Digest(rulesA) != Digest(rulesB) {
		t.Fatalf("equivalent normalized files gave different digests: %s vs %s", Digest(rulesA), Digest(rulesB))
	}

	store := Store{Path: filepath.Join(dir, "rules.json")}
	seen := map[string]string{"empty": Digest(nil)}
	check := func(label string, op Operation, host string, wantChanged bool) string {
		t.Helper()
		res, err := store.Update(op, host)
		if err != nil {
			t.Fatalf("%s %s: %v", op, host, err)
		}
		if res.Changed != wantChanged {
			t.Fatalf("%s %s: changed = %v, want %v", op, host, res.Changed, wantChanged)
		}
		loaded, err := Read(store.Path)
		if err != nil {
			t.Fatalf("read after %s %s: %v", op, host, err)
		}
		if want := Digest(loaded); res.Digest != want {
			t.Fatalf("%s %s: digest = %s, want %s", op, host, res.Digest, want)
		}
		seen[label] = res.Digest
		return res.Digest
	}

	added := check("added", Add, "one.example", true)
	if check("added-noop", Enable, "ONE.example.", false) != added {
		t.Fatal("no-op enable changed digest")
	}
	disabled := check("disabled", Disable, "one.example", true)
	if check("disabled-noop", Disable, "one.example", false) != disabled {
		t.Fatal("no-op disable changed digest")
	}
	removed := check("removed", Remove, "one.example", true)

	if added == seen["empty"] || disabled == added || disabled == seen["empty"] || removed != seen["empty"] {
		t.Fatalf("unexpected digest transitions: %v", seen)
	}
}

func TestAddDropsWWW(t *testing.T) {
	store := Store{Path: filepath.Join(t.TempDir(), "rules.json")}
	if err := os.WriteFile(store.Path, []byte(`{"www.old.example":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		op          Operation
		input, host string
		fails       bool
	}{
		{Add, "WWW.new.example.", "new.example", false},
		{Add, "www.new.example", "new.example", true},
		{Add, "www.old.example", "www.old.example", true},
		{Enable, "www.old.example", "www.old.example", false},
		{Remove, "www.old.example", "www.old.example", false},
		{Add, "www.old.example", "old.example", false},
		{Remove, "www.old.example", "www.old.example", true},
		{Add, "www.com", "www.com", false},
		{Add, "www.10.0.0.1", "www.10.0.0.1", false},
	} {
		res, err := store.Update(step.op, step.input)
		if res.Host != step.host || (err != nil) != step.fails {
			t.Errorf("%s %s: host %q, err = %v", step.op, step.input, res.Host, err)
		}
	}
	want := map[string]bool{"new.example": true, "old.example": true, "www.com": true, "www.10.0.0.1": true}
	if rules, err := Read(store.Path); err != nil || !maps.Equal(rules, want) {
		t.Fatalf("saved %v, err = %v", rules, err)
	}
}

func TestResolvePathAnchorsRelativePaths(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	fileA := filepath.Join(dirA, "rules.json")
	fileB := filepath.Join(dirB, "rules.json")
	if err := os.WriteFile(fileA, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dirA)
	relA, err := ResolvePath("rules.json")
	if err != nil {
		t.Fatal(err)
	}
	absA, err := ResolvePath(fileA)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(relA) || relA != absA {
		t.Fatalf("dirA relative = %q, absolute = %q", relA, absA)
	}
	target := filepath.Join(dirB, "nested")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, "linked"); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dirB)
	relB, err := ResolvePath("rules.json")
	if err != nil {
		t.Fatal(err)
	}
	if relA == relB {
		t.Fatalf("different directories resolved to same path %q", relA)
	}
	t.Chdir(dirA)
	linked, err := ResolvePath("linked/../rules.json")
	if err != nil || linked != relB {
		t.Fatalf("relative symlink before parent resolved to %q, want %q (err=%v)", linked, relB, err)
	}
	t.Chdir(dirB)

	// Non-existent relative leaf resolves against cwd, not a bare filename.
	missingRel, err := ResolvePath("new-rules.json")
	if err != nil {
		t.Fatal(err)
	}
	missingAbs, err := ResolvePath(filepath.Join(dirB, "new-rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(missingRel) || missingRel != missingAbs {
		t.Fatalf("missing relative = %q, absolute = %q", missingRel, missingAbs)
	}
}

func TestCreateKeepsExistingRules(t *testing.T) {
	store := Store{Path: filepath.Join(t.TempDir(), "new", "rules.json"), CreateDir: true}
	if err := store.Create(); err != nil {
		t.Fatal(err)
	}
	if rules, err := Read(store.Path); err != nil || len(rules) != 0 {
		t.Fatalf("new file: %v, err = %v", rules, err)
	}
	if _, err := store.Update(Add, "a.example"); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(); err != nil {
		t.Fatal(err)
	}
	if rules, err := Read(store.Path); err != nil || !rules["a.example"] {
		t.Fatalf("existing file: %v, err = %v", rules, err)
	}
	if names, _ := filepath.Glob(filepath.Join(filepath.Dir(store.Path), ".nashkan-rules-*")); len(names) != 0 {
		t.Fatalf("left temporary files: %v", names)
	}
}
