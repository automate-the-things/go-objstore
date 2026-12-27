// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package surface

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// CommandFile is the command baseline's path from the repository root.
const CommandFile = "api/surface/command.txt"

// Commands returns the command tree under root, one sorted line per command,
// alias, positional argument and flag:
//
//	objstore/get command
//	objstore/get.1 required-argument <key>
//	objstore/get.--metadata flag bool = "false"
//
// A flag is listed at the command that defines it, and a persistent flag has
// its own kind. Hidden and deprecated entries are listed too: scripts can use
// them. The help flag, which cobra adds to every command, is not.
func Commands(root *cobra.Command) []string {
	// cobra adds these when the command runs.
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	var lines []string
	addCommand(&lines, "", root)
	slices.Sort(lines)
	return slices.Compact(lines)
}

func addCommand(lines *[]string, parent string, cmd *cobra.Command) {
	name := parent + cmd.Name()
	add := func(format string, args ...any) {
		*lines = append(*lines, name+fmt.Sprintf(format, args...))
	}
	add(" command")
	if cmd.Runnable() {
		add(" runs")
	}
	for _, alias := range cmd.Aliases {
		add(" alias %s", alias)
	}
	for i, arg := range strings.Fields(cmd.Use)[1:] {
		kind := requiredPrefix + "argument"
		if strings.HasPrefix(arg, "[") {
			kind = "argument"
		}
		add(".%d %s %s", i+1, kind, arg)
	}

	cmd.InitDefaultVersionFlag()
	addFlags := func(kind string, flags *pflag.FlagSet) {
		flags.VisitAll(func(f *pflag.Flag) {
			if f.Name == "help" {
				return
			}
			kind := kind
			if slices.Contains(f.Annotations[cobra.BashCompOneRequiredFlag], "true") {
				kind = requiredPrefix + kind
			}
			add(".--%s %s %s = %q", f.Name, kind, f.Value.Type(), f.DefValue)
			if f.NoOptDefVal != "" {
				add(".--%s without-value %q", f.Name, f.NoOptDefVal)
			}
			if f.Shorthand != "" {
				add(".-%s shorthand --%s", f.Shorthand, f.Name)
			}
		})
	}
	addFlags("flag", cmd.LocalNonPersistentFlags())
	addFlags("persistent-flag", cmd.PersistentFlags())

	for _, sub := range cmd.Commands() {
		addCommand(lines, name+"/", sub)
	}
}
