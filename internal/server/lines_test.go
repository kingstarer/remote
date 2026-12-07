package server

import (
	"reflect"
	"testing"

	"remote/internal/proto"
)

func TestSplitFileLines(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"trailing newline dropped", "a\nb\nc\n", []string{"a", "b", "c"}},
		{"crlf", "a\r\nb\r\n", []string{"a", "b"}},
		{"no trailing newline", "a\nb", []string{"a", "b"}},
		{"blank lines kept", "\n\n", []string{"", ""}},
	}
	for _, c := range cases {
		if got := splitFileLines(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: splitFileLines(%q) = %#v, want %#v", c.name, c.in, got, c.want)
		}
	}
}

func TestSliceLineRange(t *testing.T) {
	cases := []struct {
		name     string
		req      proto.LinesRequest
		total    int
		from, to int
	}{
		{"head default n", proto.LinesRequest{Mode: proto.LinesHead}, 5, 1, 5},
		{"head n=2", proto.LinesRequest{Mode: proto.LinesHead, N: 2}, 5, 1, 2},
		{"head n beyond end", proto.LinesRequest{Mode: proto.LinesHead, N: 99}, 5, 1, 5},
		{"tail default n", proto.LinesRequest{Mode: proto.LinesTail}, 5, 1, 5},
		{"tail n=2", proto.LinesRequest{Mode: proto.LinesTail, N: 2}, 5, 4, 5},
		{"range middle", proto.LinesRequest{Mode: proto.LinesRange, From: 2, To: 4}, 5, 2, 4},
		{"range to end", proto.LinesRequest{Mode: proto.LinesRange, From: 2}, 5, 2, 5},
		{"range clamped", proto.LinesRequest{Mode: proto.LinesRange, From: 2, To: 99}, 5, 2, 5},
		{"range past end", proto.LinesRequest{Mode: proto.LinesRange, From: 9, To: 12}, 5, 0, 0},
		{"range inverted", proto.LinesRequest{Mode: proto.LinesRange, From: 4, To: 2}, 5, 0, 0},
		{"empty file", proto.LinesRequest{Mode: proto.LinesHead}, 0, 0, 0},
	}
	for _, c := range cases {
		from, to := sliceLineRange(c.req, c.total)
		if from != c.from || to != c.to {
			t.Errorf("%s: sliceLineRange(%+v, total=%d) = (%d,%d), want (%d,%d)",
				c.name, c.req, c.total, from, to, c.from, c.to)
		}
	}
}
