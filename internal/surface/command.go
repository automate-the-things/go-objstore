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

// maxArguments is the largest number of positional arguments that is listed
// by itself. It is more than any command takes.
const maxArguments = 8

// Commands returns the command tree under root, one sorted line per command,
// alias, positional argument, accepted number of arguments and flag:
//
//	objstore/get command
//	objstore/get accepts 1 arguments
//	objstore/get.1 required-argument <key>
//	objstore/get.--metadata flag bool = "false"
//
// A flag is listed at the command that defines it, and a persistent flag has
// its own kind. The positional arguments come from the usage text, and the
// accepted numbers from the command's validator, which is what refuses a call.
// Hidden and deprecated entries are listed too: scripts can use
// them. The help flag, which cobra adds to every command, is not.
//
// A subcommand takes the persistent flags of its parents too. What takes one
// away from it has a line of its own, which counts as required:
//
//	objstore/get.--server required-override of objstore.--server
//	objstore/get.flags required-as-arguments
//
// The first is a flag that hides the one of a parent and does not accept the
// same calls, whichever of the two is the new one. The second is a command that
// does not parse its flags.
func Commands(root *cobra.Command) []string {
	// cobra adds these when the command runs.
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	var lines []string
	addCommand(&lines, "", root)
	slices.Sort(lines)
	return slices.Compact(lines)
}

// acceptsArguments reports whether the command runs with n positional
// arguments.
func acceptsArguments(cmd *cobra.Command, n int) bool {
	argument := "x"
	if len(cmd.ValidArgs) > 0 {
		argument, _, _ = strings.Cut(cmd.ValidArgs[0], "\t") // a description follows
	}
	return cmd.ValidateArgs(slices.Repeat([]string{argument}, n)) == nil
}

// overridden returns the nearest parent of cmd with a persistent flag that f
// hides, when a call that uses the one of the parent can fail with f or mean
// something else. It is empty when there is none.
func overridden(cmd *cobra.Command, f *pflag.Flag) string {
	for parent := cmd.Parent(); parent != nil; parent = parent.Parent() {
		inherited := parent.PersistentFlags().Lookup(f.Name)
		if inherited == nil {
			continue
		}
		if f.Value.Type() == inherited.Value.Type() && f.DefValue == inherited.DefValue &&
			f.NoOptDefVal == inherited.NoOptDefVal &&
			(inherited.Shorthand == "" || f.Shorthand == inherited.Shorthand) {
			return ""
		}
		return strings.ReplaceAll(parent.CommandPath(), " ", "/")
	}
	return ""
}

func addCommand(lines *[]string, parent string, cmd *cobra.Command) {
	name := parent + cmd.Name()
	add := func(format string, args ...any) {
		*lines = append(*lines, name+fmt.Sprintf(format, args...))
	}
	add(" command")
	if cmd.Runnable() {
		add(" runs")
		for n := range maxArguments + 1 {
			if acceptsArguments(cmd, n) {
				add(" accepts %d arguments", n)
			}
		}
		if acceptsArguments(cmd, maxArguments+1) {
			add(" accepts more arguments")
		}
		if cmd.DisableFlagParsing {
			add(".flags %sas-arguments", requiredPrefix)
		}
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
			if owner := overridden(cmd, f); owner != "" {
				add(".--%s %soverride of %s.--%s", f.Name, requiredPrefix, owner, f.Name)
			}
		})
	}
	addFlags("flag", cmd.LocalNonPersistentFlags())
	addFlags("persistent-flag", cmd.PersistentFlags())

	for _, sub := range cmd.Commands() {
		addCommand(lines, name+"/", sub)
	}
}
