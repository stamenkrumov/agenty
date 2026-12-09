package main

// Unit tests for the st_set jq-format rewrite (LOCA-24 Phase 1).
//
// The state file is read AND written by the bash watcher, the wrapper and the
// sessions, so the Go rewrite must produce jq-1.7's exact output bytes:
// 2-space indent, key order preserved (new keys appended), number literals
// kept as-is, jq string escaping, empty containers inline, trailing newline.
// Every `want` below is a golden captured from the real `jq --arg f F --arg v
// V '.[$f] = $v'` on this box (jq-1.7); wantOK=false cases are the ones where
// jq errors (rc!=0) — st_set must then leave the file untouched.
//
// The end-to-end contract lives in tests/go-status-parity.sh (--once section);
// this pins the format edge cases the fixtures never produce.

import "testing"

var jqCases = []struct {
	name                string
	input, field, value string
	want                string
	wantOK              bool
}{
	{
		name:  "append",
		input: "{\"project\":\"/x\",\"n\":1}", field: "a", value: "v",
		want:   "{\n  \"project\": \"/x\",\n  \"n\": 1,\n  \"a\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "replace",
		input: "{\"project\":\"/x\",\"n\":1}", field: "project", value: "y",
		want:   "{\n  \"project\": \"y\",\n  \"n\": 1\n}\n",
		wantOK: true,
	},
	{
		name:  "nested",
		input: "{\"a\":{\"b\":1},\"c\":[1,2]}", field: "d", value: "v",
		want:   "{\n  \"a\": {\n    \"b\": 1\n  },\n  \"c\": [\n    1,\n    2\n  ],\n  \"d\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "emptyobj",
		input: "{}", field: "k", value: "v",
		want:   "{\n  \"k\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "null",
		input: "null", field: "k", value: "v",
		want:   "{\n  \"k\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "array",
		input: "[1,2]", field: "k", value: "v",
		want:   "",
		wantOK: false,
	},
	{
		name:  "string",
		input: "\"str\"", field: "k", value: "v",
		want:   "",
		wantOK: false,
	},
	{
		name:  "number",
		input: "5", field: "k", value: "v",
		want:   "",
		wantOK: false,
	},
	{
		name:  "bool",
		input: "true", field: "k", value: "v",
		want:   "",
		wantOK: false,
	},
	{
		name:  "emptyinput",
		input: "", field: "k", value: "v",
		want:   "",
		wantOK: true,
	},
	{
		name:  "invalid",
		input: "{oops", field: "k", value: "v",
		want:   "",
		wantOK: false,
	},
	{
		name:  "escapedkey",
		input: "{\"a\\\"b\":1}", field: "a\"b", value: "v",
		want:   "{\n  \"a\\\"b\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "escapedval",
		input: "{\"k\":\"old\"}", field: "k", value: "new\nline\ttab\\slash\"q",
		want:   "{\n  \"k\": \"new\\nline\\ttab\\\\slash\\\"q\"\n}\n",
		wantOK: true,
	},
	{
		name:  "unicode",
		input: "{\"\u00e9\":\"\u00fc\"}", field: "\u00e9", value: "\u00fc2",
		want:   "{\n  \"\u00e9\": \"\u00fc2\"\n}\n",
		wantOK: true,
	},
	{
		name:  "twovals",
		input: "{\"a\":1}{\"b\":2}", field: "k", value: "v",
		want:   "{\n  \"a\": 1,\n  \"k\": \"v\"\n}\n{\n  \"b\": 2,\n  \"k\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "numlit",
		input: "{\"big\":12345678901234567890,\"f\":1.50,\"neg\":-0}", field: "x", value: "1",
		want:   "{\n  \"big\": 12345678901234567890,\n  \"f\": 1.50,\n  \"neg\": -0,\n  \"x\": \"1\"\n}\n",
		wantOK: true,
	},
	{
		name:  "wsinput",
		input: "   ", field: "k", value: "v",
		want:   "",
		wantOK: true,
	},
	{
		name:  "spacing",
		input: "{\"a\": 1, \"b\": 2}", field: "k", value: "v",
		want:   "{\n  \"a\": 1,\n  \"b\": 2,\n  \"k\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "trailws",
		input: "{\"a\":1}   ", field: "k", value: "v",
		want:   "{\n  \"a\": 1,\n  \"k\": \"v\"\n}\n",
		wantOK: true,
	},
	{
		name:  "emptycont",
		input: "{\"a\":{},\"b\":[]}", field: "z", value: "1",
		want:   "{\n  \"a\": {},\n  \"b\": [],\n  \"z\": \"1\"\n}\n",
		wantOK: true,
	},
	{
		name:  "partial",
		input: "{\"a\":1}{oops", field: "k", value: "v",
		want:   "",
		wantOK: false,
	},
	{
		name:  "deep",
		input: "{\"o\":{\"arr\":[{\"x\":1},[2,{\"y\":null}]]}}", field: "k", value: "v",
		want:   "{\n  \"o\": {\n    \"arr\": [\n      {\n        \"x\": 1\n      },\n      [\n        2,\n        {\n          \"y\": null\n        }\n      ]\n    ]\n  },\n  \"k\": \"v\"\n}\n",
		wantOK: true,
	},
}

func TestJqSetString(t *testing.T) {
	for _, c := range jqCases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := jqSetString(c.input, c.field, c.value)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v (got %q)", ok, c.wantOK, got)
			}
			if ok && got != c.want {
				t.Errorf("output differs from the jq golden:\ngot:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}
