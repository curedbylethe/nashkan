package domainrules

import (
	"fmt"
	"os"
	"path/filepath"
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
