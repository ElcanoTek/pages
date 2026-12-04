// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.

package install

import (
	"strings"
	"testing"
)

// The Fedora caddy package's stock Caddyfile, comments trimmed.
const stockCaddyfile = "# The Caddyfile is an easy way to configure your Caddy web server.\n\nhttp:// {\n\troot * /usr/share/caddy\n\tfile_server\n}\n\nimport Caddyfile.d/*.caddyfile\n"

func TestEnsureCaddyGlobals(t *testing.T) {
	for _, c := range []struct{ name, in, email, want string }{
		{
			name: "no global block, no email",
			in:   stockCaddyfile,
			want: "# The Caddyfile is an easy way to configure your Caddy web server.\n\n{\n\tservers {\n\t\tprotocols h1 h2\n\t}\n}\n\nhttp:// {\n\troot * /usr/share/caddy\n\tfile_server\n}\n\nimport Caddyfile.d/*.caddyfile\n",
		},
		{
			name:  "no global block, email",
			in:    "import conf.d/*.caddy\n",
			email: "ops@example.org",
			want:  "{\n\temail ops@example.org\n\tservers {\n\t\tprotocols h1 h2\n\t}\n}\n\nimport conf.d/*.caddy\n",
		},
		{
			name: "email-only global block (the live box's shape)",
			in:   "{\n\temail ops@contoso.example\n}\nhttp:// {\n    root * /usr/share/caddy\n    file_server\n}\nimport Caddyfile.d/*.caddyfile\nimport conf.d/*.caddy\n",
			want: "{\n\temail ops@contoso.example\n\tservers {\n\t\tprotocols h1 h2\n\t}\n}\nhttp:// {\n    root * /usr/share/caddy\n    file_server\n}\nimport Caddyfile.d/*.caddyfile\nimport conf.d/*.caddy\n",
		},
		{
			name:  "email already set is kept, not replaced",
			in:    "{\n\temail ops@example.org\n}\n",
			email: "other@example.org",
			want:  "{\n\temail ops@example.org\n\tservers {\n\t\tprotocols h1 h2\n\t}\n}\n",
		},
		{
			name: "empty file",
			in:   "",
			want: "{\n\tservers {\n\t\tprotocols h1 h2\n\t}\n}\n",
		},
		{
			name: "explicit protocols left alone",
			in:   "{\n\tservers {\n\t\tprotocols h1 h2 h3\n\t}\n}\n",
			want: "{\n\tservers {\n\t\tprotocols h1 h2 h3\n\t}\n}\n",
		},
		{
			name: "hand-written servers option left alone",
			in:   "{\n\tservers {\n\t\ttimeouts {\n\t\t\tread_body 10s\n\t\t}\n\t}\n}\n",
			want: "{\n\tservers {\n\t\ttimeouts {\n\t\t\tread_body 10s\n\t\t}\n\t}\n}\n",
		},
		{
			// Only :80 is covered; :443 would keep h3, but the block is the
			// operator's: left alone (bootstrap warns, doctor advises).
			name: "listener-scoped servers option left alone",
			in:   "{\n\tservers :80 {\n\t\tprotocols h1 h2c\n\t}\n}\n",
			want: "{\n\tservers :80 {\n\t\tprotocols h1 h2c\n\t}\n}\n",
		},
		{
			name: "one-line global block is not parsed",
			in:   "{ email ops@example.org }\n",
			want: "{ email ops@example.org }\n",
		},
	} {
		got, _ := EnsureCaddyGlobals([]byte(c.in), c.email)
		if string(got) != c.want {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", c.name, got, c.want)
			continue
		}
		// Idempotent: a rerun (with or without the email) changes nothing.
		for _, email := range []string{c.email, ""} {
			if again, _ := EnsureCaddyGlobals(got, email); string(again) != string(got) {
				t.Errorf("%s: rerun with email %q changed the file:\n%s", c.name, email, again)
			}
		}
	}
}

// A bootstrap without an email followed by one with an email must still leave
// exactly one global block: Caddy rejects a second.
func TestEnsureCaddyGlobalsNoEmailThenEmail(t *testing.T) {
	first, _ := EnsureCaddyGlobals([]byte(stockCaddyfile), "")
	second, _ := EnsureCaddyGlobals(first, "ops@example.org")
	out := string(second)
	if n := strings.Count(out, "\n{\n") + strings.Count(out[:2], "{\n"); n != 1 {
		t.Fatalf("%d global blocks:\n%s", n, out)
	}
	if strings.Count(out, "protocols h1 h2") != 1 || !strings.Contains(out, "{\n\tservers {\n\t\tprotocols h1 h2\n\t}\n\temail ops@example.org\n}\n") {
		t.Fatalf("email not merged into the existing block:\n%s", out)
	}
}

func TestCaddyGlobalProtocols(t *testing.T) {
	for _, c := range []struct {
		in    string
		state CaddyGlobalState
		value string
	}{
		{stockCaddyfile, CaddyNoProtocols, ""},
		{"{\n\temail a@b.c\n}\n", CaddyNoProtocols, ""},
		{"# note\n{\n\temail a@b.c\n\tservers {\n\t\tprotocols h1 h2\n\t}\n}\nx.example {\n}\n", CaddyProtocolsSet, "h1 h2"},
		{"{\n\tservers {\n\t\tprotocols h1 h2 h3 # default\n\t}\n}\n", CaddyProtocolsSet, "h1 h2 h3"},
		{"{\n\tservers {\n\t\ttrusted_proxies static private_ranges\n\t}\n}\n", CaddyServersWithoutProtocols, ""},
		{"{ email a@b.c }\n", CaddyUnrecognised, ""},
		{"{\n\temail a@b.c\n", CaddyUnrecognised, ""},
		// servers options apply per listener address: h3 on any listener is
		// reported, whatever a later block says.
		{"{\n\tservers :443 {\n\t\tprotocols h1 h2 h3\n\t}\n\tservers :8443 {\n\t\tprotocols h1 h2\n\t}\n}\n", CaddyProtocolsSet, "h1 h2 h3"},
		{"{\n\tservers {\n\t\tprotocols h1 h2\n\t}\n\tservers :443 {\n\t\tprotocols h1 h2 h3\n\t}\n}\n", CaddyProtocolsSet, "h1 h2 h3"},
		// Only a listener-scoped block limits protocols: the others keep h3.
		{"{\n\tservers :80 {\n\t\tprotocols h1 h2c\n\t}\n}\n", CaddyServersWithoutProtocols, ""},
		// An unscoped block covers every server; a scoped one without h3
		// beside it changes nothing.
		{"{\n\tservers {\n\t\tprotocols h1 h2\n\t}\n\tservers :8443 {\n\t\tprotocols h1\n\t}\n}\n", CaddyProtocolsSet, "h1 h2"},
		// `protocols` outside a servers option is not a server setting.
		{"{\n\tlog {\n\t\tprotocols h1\n\t}\n}\n", CaddyNoProtocols, ""},
		// A site block's own `protocols` (inside a site) is not global.
		{"x.example {\n\tprotocols h1\n}\n", CaddyNoProtocols, ""},
	} {
		if state, value := CaddyGlobalProtocols([]byte(c.in)); state != c.state || value != c.value {
			t.Errorf("%q: got (%v, %q), want (%v, %q)", c.in, state, value, c.state, c.value)
		}
	}
}
