package utils_test

import (
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/TimCares/go-dockerctl/internal/utils"
)

func TestUniqueStringListRejectsDuplicates(t *testing.T) {
	var list utils.UniqueStringList
	err := yaml.Unmarshal([]byte("- a\n- a\n"), &list)
	if err == nil {
		t.Fatalf("expected duplicate error, got %v", list)
	}
}

func TestUniqueStringListKeepsOrder(t *testing.T) {
	var list utils.UniqueStringList
	if err := yaml.Unmarshal([]byte("- a\n- b\n"), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0] != "a" || list[1] != "b" {
		t.Fatalf("got %v", list)
	}
}
