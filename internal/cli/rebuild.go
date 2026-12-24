// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.

package cli

import "github.com/ElcanoTek/pages/internal/ops/update"

func init() {
	Register(&Command{
		Name:   "rebuild",
		Hidden: true, // removed; it stays only to say what replaced it
		Run:    func([]string) int { return Fail("rebuild", "%s", update.ErrSourceBuild) },
	})
}
