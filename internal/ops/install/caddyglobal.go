// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.

package install

import (
	"strings"
)

// CaddyProtocols is the global `servers` option bootstrap puts in the main
// Caddyfile. HTTP/1.1 and HTTP/2 only: Caddy otherwise advertises HTTP/3
// (Alt-Svc h3) on UDP 443, which bootstrap's firewall (the https service:
// TCP 443) never opens, so every browser tries QUIC, times out and falls back
// on each fresh visit.
const CaddyProtocols = "\tservers {\n\t\tprotocols h1 h2\n\t}\n"

// CaddyGlobalState is what the main Caddyfile's global options block says
// about the served protocols.
type CaddyGlobalState int

const (
	// CaddyNoProtocols: no `protocols` option, so Caddy's default (h1 h2 h3).
	CaddyNoProtocols CaddyGlobalState = iota
	// CaddyServersWithoutProtocols: a hand-written global `servers` option
	// without `protocols`; bootstrap does not merge into it.
	CaddyServersWithoutProtocols
	// CaddyProtocolsSet: a `protocols` option is present (its value is
	// returned alongside).
	CaddyProtocolsSet
	// CaddyUnrecognised: the file opens with something that looks like a
	// global block bootstrap cannot parse (e.g. `{ email x }` on one line).
	CaddyUnrecognised
)

type caddyGlobal struct {
	lines      []string // the file split after each "\n"
	first      int      // index of the first non-blank, non-comment line (-1: none)
	open, end  int      // global block's `{` and matching `}` lines (-1: none)
	email      bool     // an `email` option at depth 1
	servers    bool     // a `servers` option at depth 1
	protocols  string   // the `protocols` option's arguments, if any
	unparsable bool
}

// caddyCode strips a trailing comment (a `#` at a token start).
func caddyCode(line string) string {
	for i := 0; i < len(line); i++ {
		if line[i] == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			return line[:i]
		}
	}
	return line
}

func parseCaddyGlobal(src []byte) caddyGlobal {
	g := caddyGlobal{lines: strings.SplitAfter(string(src), "\n"), first: -1, open: -1, end: -1}
	for i, l := range g.lines {
		if strings.TrimSpace(caddyCode(l)) != "" {
			g.first = i
			break
		}
	}
	if g.first < 0 {
		return g
	}
	head := strings.TrimSpace(caddyCode(g.lines[g.first]))
	if head != "{" {
		if strings.HasPrefix(head, "{") {
			g.unparsable = true
		}
		return g
	}
	g.open = g.first
	depth := 1
	for i := g.open + 1; i < len(g.lines); i++ {
		code := strings.TrimSpace(caddyCode(g.lines[i]))
		fields := strings.Fields(code)
		if depth == 1 && len(fields) > 0 {
			switch fields[0] {
			case "email":
				g.email = true
			case "servers":
				g.servers = true
			}
		}
		if len(fields) > 0 && fields[0] == "protocols" {
			g.protocols = strings.Join(fields[1:], " ")
			if g.protocols == "" {
				g.protocols = "(none)"
			}
		}
		depth += strings.Count(code, "{") - strings.Count(code, "}")
		if depth <= 0 {
			g.end = i
			return g
		}
	}
	g.unparsable = true // unterminated
	return g
}

// CaddyGlobalProtocols reports what the main Caddyfile's global options block
// says about served protocols, with the `protocols` arguments when set.
func CaddyGlobalProtocols(src []byte) (CaddyGlobalState, string) {
	g := parseCaddyGlobal(src)
	switch {
	case g.unparsable:
		return CaddyUnrecognised, ""
	case g.protocols != "":
		return CaddyProtocolsSet, g.protocols
	case g.servers:
		return CaddyServersWithoutProtocols, ""
	}
	return CaddyNoProtocols, ""
}

// EnsureCaddyGlobals returns the main Caddyfile src with one global options
// block holding `email <email>` (when email is non-empty and the block has no
// email yet) and `servers { protocols h1 h2 }` (unless the block already sets
// `protocols` or has a hand-written `servers` option). An existing global
// block is extended in place, never duplicated: Caddy rejects two. Running it
// again on its own output changes nothing. The returned state says why the
// protocols were left alone, if they were.
func EnsureCaddyGlobals(src []byte, email string) ([]byte, CaddyGlobalState) {
	g := parseCaddyGlobal(src)
	if g.unparsable {
		return src, CaddyUnrecognised
	}
	state := CaddyNoProtocols
	switch {
	case g.protocols != "":
		state = CaddyProtocolsSet
	case g.servers:
		state = CaddyServersWithoutProtocols
	}
	var add strings.Builder
	if email != "" && !g.email {
		add.WriteString("\temail " + email + "\n")
	}
	if state == CaddyNoProtocols {
		add.WriteString(CaddyProtocols)
	}
	if add.Len() == 0 {
		return src, state
	}
	var b strings.Builder
	if g.open < 0 {
		// No global block: it must be the file's first block, so it goes in
		// front of the first non-comment line (leading comments stay on top).
		at := g.first
		if at < 0 {
			at = len(g.lines)
		}
		for _, l := range g.lines[:at] {
			b.WriteString(l)
		}
		if at > 0 && g.lines[at-1] != "" && !strings.HasSuffix(g.lines[at-1], "\n") {
			b.WriteString("\n")
		}
		b.WriteString("{\n" + add.String() + "}\n")
		if at < len(g.lines) {
			b.WriteString("\n")
		}
		for _, l := range g.lines[at:] {
			b.WriteString(l)
		}
		return []byte(b.String()), CaddyNoProtocols
	}
	for i, l := range g.lines {
		if i == g.end {
			b.WriteString(add.String())
		}
		b.WriteString(l)
	}
	return []byte(b.String()), state
}
