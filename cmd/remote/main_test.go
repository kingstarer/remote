package main

import (
	"flag"
	"reflect"
	"testing"
)

// TestReorderArgs pins the flag hoisting that makes `remote bytes <path>
// --from 0 --hex` (the order shown in the usage text) actually work: Go's flag
// package would otherwise stop at <path> and silently ignore everything after.
func TestReorderArgs(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.Int("from", 0, "")
	fs.Int("len", 0, "")
	fs.String("glob", "", "")
	fs.Bool("hex", false, "")
	fs.Bool("recurse", false, "")

	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"flags first, unchanged", []string{"--from", "0", "--hex", "p"}, []string{"--from", "0", "--hex", "p"}},
		{"flags after path", []string{"p", "--from", "0", "--len", "16", "--hex"}, []string{"--from", "0", "--len", "16", "--hex", "p"}},
		{"flag between two positionals", []string{"pat", "p", "--recurse"}, []string{"--recurse", "pat", "p"}},
		{"equals form", []string{"p", "--len=32", "--hex"}, []string{"--len=32", "--hex", "p"}},
		{"single dash form", []string{"p", "-hex"}, []string{"-hex", "p"}},
		{"string flag keeps its value with it", []string{"p", "--glob", "*.go"}, []string{"--glob", "*.go", "p"}},
		{"unknown dash token stays positional", []string{"-D", "p"}, []string{"-D", "p"}},
		{"terminator preserved", []string{"--from", "1", "--", "--hex"}, []string{"--from", "1", "--", "--hex"}},
		{"no args", nil, nil},
	}
	for _, c := range cases {
		if got := reorderArgs(fs, c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: reorderArgs(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// TestReorderArgsThenParse checks the end-to-end effect: the flags are really
// picked up no matter where they were written.
func TestReorderArgsThenParse(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	from := fs.Int("from", -1, "")
	length := fs.Int("len", -1, "")
	hex := fs.Bool("hex", false, "")
	parseArgs(fs, []string{"D:\\x\\gbk.log", "--from", "0", "--len", "16", "--hex"})
	rest := fs.Args()
	if *from != 0 || *length != 16 || !*hex {
		t.Fatalf("flags not parsed: from=%d len=%d hex=%v", *from, *length, *hex)
	}
	if len(rest) != 1 || rest[0] != "D:\\x\\gbk.log" {
		t.Fatalf("positional args wrong: %q", rest)
	}

	// A "--" terminator still protects a positional that looks like a flag.
	fs2 := flag.NewFlagSet("t", flag.ContinueOnError)
	n := fs2.Int("n", -1, "")
	parseArgs(fs2, []string{"--", "-n", "path"})
	if *n != -1 {
		t.Fatalf("-n after -- must stay positional, got n=%d", *n)
	}
	if got := fs2.Args(); len(got) != 2 || got[0] != "-n" || got[1] != "path" {
		t.Fatalf("positional args wrong: %q", got)
	}
}
