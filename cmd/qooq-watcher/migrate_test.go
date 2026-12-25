package main

import (
	"bytes"
	"strings"
	"testing"
)

// Argument mistakes are caught before any database is opened.
func TestRunMigrateArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "usage"},
		{[]string{"frobnicate"}, 2, "usage"},
		{[]string{"export", "--account", "acme"}, 1, "--out is required"},
		{[]string{"export", "--account", "acme", "--out", "x"}, 1, "at least 16"},
		{[]string{"import"}, 1, "exactly one bundle"},
	} {
		var out, errb bytes.Buffer
		code := runMigrate(tc.args, strings.NewReader("short\n"), &out, &errb)
		if code != tc.code || !strings.Contains(errb.String(), tc.want) {
			t.Errorf("%v: code %d, stderr %q; want %d and %q", tc.args, code, errb.String(), tc.code, tc.want)
		}
		if out.Len() != 0 {
			t.Errorf("%v: wrote to stdout: %q", tc.args, out.String())
		}
	}
}
