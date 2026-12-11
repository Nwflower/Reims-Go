package cli

import (
	"flag"
	"testing"
)

func TestOptFlagsParsingAndConflicts(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var opts optFlagList
	fs.Var(&opts, "opt", "Driver option")
	if err := fs.Parse([]string{"--opt", "cpus=4", "--opt", "headless=true", "--opt", "memory=8G", "--opt", "zero=0"}); err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	dst := map[string]any{"cpus": 8}
	// Default (non-explicit) top-level value may be overridden by --opt.
	if err := mergeOptFlags(dst, map[string]bool{}, &opts); err != nil {
		t.Fatalf("mergeOptFlags without explicit conflict failed: %v", err)
	}
	if dst["cpus"] != 4 || dst["headless"] != true || dst["memory"] != "8G" || dst["zero"] != 0 {
		t.Fatalf("unexpected merged options: %#v", dst)
	}

	// Explicit top-level flag conflicts with --opt of the same key.
	if err := mergeOptFlags(map[string]any{}, map[string]bool{"cpus": true}, &opts); err == nil {
		t.Fatal("expected conflict error when both --cpus and --opt cpus=... are passed")
	}

	// Duplicate --opt key fails.
	var dup optFlagList
	if err := dup.Set("a=1"); err != nil {
		t.Fatal(err)
	}
	if err := dup.Set("a=2"); err == nil {
		t.Fatal("expected duplicate --opt key error")
	}
	// Missing '=' fails.
	if err := dup.Set("invalid"); err == nil {
		t.Fatal("expected malformed --opt error")
	}
}
