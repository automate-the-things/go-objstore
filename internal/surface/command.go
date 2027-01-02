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
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// CommandFile is the command baseline's path from the repository root.
const CommandFile = "api/surface/command.txt"

const (
	// maxArguments is the largest number of positional arguments that has a line of
	// its own in any case. A larger number has one when the command has a maximum.
	maxArguments = 8

	// manyArguments is more than a call can have: Linux, which takes the most, has room
	// for fewer pointers to them. A command that accepts so many has no maximum.
	manyArguments = 1 << 20

	kindAccepts   = "accepts"
	moreArguments = " " + kindAccepts + " more arguments"
)

// The kinds of the lines for the flag groups of a command.
const (
	kindExclusion = requiredPrefix + "exclusion"
	kindTogether  = requiredPrefix + "together"
	kindOneOf     = requiredPrefix + "one-of"
	groupSymbol   = ".flags"

	kindPersistentFlag = "persistent-flag"
)

// flagGroups pairs each kind with the annotation in which cobra keeps the
// groups. cobra does not export these names.
var flagGroups = []struct{ kind, annotation string }{
	{kindExclusion, "cobra_annotation_mutually_exclusive"},
	{kindTogether, "cobra_annotation_required_if_others_set"},
	{kindOneOf, "cobra_annotation_one_required"},
}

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
// A command without a maximum has the line
//
//	objstore/help accepts more arguments
//
// after the numbers to maxArguments. Any other has a line for each number up to its
// maximum, so that a new maximum and a lower one both remove a line.
//
// Hidden and deprecated entries are listed too: scripts can use
// them. So is the help flag, which cobra adds to every command without one of
// its own.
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
//
// The flag groups that cobra checks are listed at each command that runs and
// has all their flags, its own or those of its parents:
//
//	objstore/put.flags required-exclusion --a --b
//	objstore/put.flags required-together --a --b
//	objstore/put.flags required-one-of --a --b --c
//
// The first two are pairs: a call cannot have both flags, or needs both when it
// has one. A larger group has a line for each of its pairs. The third is a whole
// group, of which a call needs at least one flag. CompareCommands judges them.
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
				add(" %s %d arguments", kindAccepts, n)
			}
		}
		next := maxArguments + 1
		if acceptsArguments(cmd, next) && acceptsArguments(cmd, manyArguments) {
			add(moreArguments)
		} else {
			for ; acceptsArguments(cmd, next); next++ {
				add(" %s %d arguments", kindAccepts, next)
			}
		}
		if cmd.DisableFlagParsing {
			add(groupSymbol+" %sas-arguments", requiredPrefix)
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

	// cobra adds these when the command runs, the help flag first.
	cmd.InitDefaultHelpFlag()
	cmd.InitDefaultVersionFlag()
	addFlags := func(kind string, flags *pflag.FlagSet) {
		flags.VisitAll(func(f *pflag.Flag) {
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
	addFlags(kindPersistentFlag, cmd.PersistentFlags())
	if cmd.Runnable() && !cmd.DisableFlagParsing {
		addGroups(add, cmd.Flags())
	}

	for _, sub := range cmd.Commands() {
		addCommand(lines, name+"/", sub)
	}
}

// addGroups adds the lines of the flag groups in flags. Like cobra, it leaves
// out a group with a flag that the command does not have.
func addGroups(add func(format string, args ...any), flags *pflag.FlagSet) {
	flags.VisitAll(func(f *pflag.Flag) {
		for _, group := range flagGroups {
			for _, joined := range f.Annotations[group.annotation] {
				names := strings.Fields(joined)
				if slices.ContainsFunc(names, func(name string) bool { return flags.Lookup(name) == nil }) {
					continue
				}
				slices.Sort(names)
				names = slices.Compact(names)
				if group.kind == kindOneOf {
					add(groupSymbol+" %s --%s", group.kind, strings.Join(names, " --"))
					continue
				}
				for i, first := range names {
					for _, second := range names[i+1:] {
						add(groupSymbol+" %s --%s --%s", group.kind, first, second)
					}
				}
			}
		}
	})
}

// CommandGuard is the guard of the command tree under root; see Commands.
func CommandGuard(what string, root *cobra.Command) Guard {
	lines := Commands(root)
	g := LineGuard(what, CommandFile, lines)
	g.Compare = func(committed []byte) (Difference, error) {
		old, err := parseLines(string(committed))
		if err != nil {
			return nil, err
		}
		return CompareCommands(old, lines), nil
	}
	return g
}

// CommandDiff is the difference between two lists of Commands.
type CommandDiff struct {
	LineDiff
	// Relaxed holds the lines of flag groups that are gone, and those of numbers of
	// arguments when the command no longer has a maximum. Every call that they
	// accepted still runs.
	Relaxed []string
}

// Empty reports whether the two lists are equal.
func (d CommandDiff) Empty() bool { return d.LineDiff.Empty() && len(d.Relaxed) == 0 }

// String lists the lines of the difference, one per line.
func (d CommandDiff) String() string {
	var b strings.Builder
	b.WriteString(d.LineDiff.String())
	for _, line := range d.Relaxed {
		b.WriteString("- relaxed (compatible):    " + line + "\n")
	}
	return b.String()
}

// CompareCommands compares two lists of Commands. A new flag group is
// incompatible when it refuses a call that ran before, so a new flag can
// exclude an existing one.
func CompareCommands(old, current []string) CommandDiff {
	oldGroups, oldRest := splitGroups(old)
	currentGroups, currentRest := splitGroups(current)
	var relaxed []string
	oldRest = slices.DeleteFunc(oldRest, func(line string) bool {
		lifted := maximumLifted(line, currentRest)
		if lifted {
			relaxed = append(relaxed, line)
		}
		return lifted
	})
	d := CommandDiff{LineDiff: CompareLines(oldRest, currentRest), Relaxed: relaxed}
	for _, line := range oldGroups {
		if !slices.Contains(currentGroups, line) {
			d.Relaxed = append(d.Relaxed, line)
		}
	}
	for _, line := range currentGroups {
		switch {
		case slices.Contains(oldGroups, line):
		case refusesOldCall(old, line):
			d.Required = append(d.Required, line)
		default:
			d.Added = append(d.Added, line)
		}
	}
	slices.Sort(d.Required)
	slices.Sort(d.Added)
	return d
}

// maximumLifted reports whether line is the one of a number of arguments above
// maxArguments for a command that has no maximum in current.
func maximumLifted(line string, current []string) bool {
	if kindOf(line) != kindAccepts {
		return false
	}
	n, err := strconv.Atoi(strings.Fields(line)[2])
	return err == nil && n > maxArguments && slices.Contains(current, symbolOf(line)+moreArguments)
}

// splitGroups separates the lines of the flag groups from the others.
func splitGroups(lines []string) (groups, rest []string) {
	for _, line := range lines {
		switch kindOf(line) {
		case kindExclusion, kindTogether, kindOneOf:
			groups = append(groups, line)
		default:
			rest = append(rest, line)
		}
	}
	return groups, rest
}

// refusesOldCall reports whether the flag group in line, which old does not
// have, refuses a call that the commands in old accept.
func refusesOldCall(old []string, line string) bool {
	command := strings.TrimSuffix(symbolOf(line), groupSymbol)
	if !slices.Contains(old, command+" runs") {
		return false
	}
	flags := strings.Fields(line)[2:]
	existed := func(flag string) bool { return flagKind(old, command, flag) != "" }
	switch kindOf(line) {
	case kindExclusion:
		return !slices.ContainsFunc(flags, func(flag string) bool { return !existed(flag) })
	case kindTogether:
		return slices.ContainsFunc(flags, existed)
	}
	// Every old call has one of the flags when one was required, or when an
	// old group is a part of this one.
	if slices.ContainsFunc(flags, func(flag string) bool { return isRequired(flagKind(old, command, flag)) }) {
		return false
	}
	return !slices.ContainsFunc(old, func(other string) bool {
		return symbolOf(other) == symbolOf(line) && kindOf(other) == kindOneOf &&
			!slices.ContainsFunc(strings.Fields(other)[2:], func(flag string) bool { return !slices.Contains(flags, flag) })
	})
}

// flagKind returns the kind of the flag that command takes, which is its own
// or the persistent one of the nearest parent. It is empty when there is none.
func flagKind(lines []string, command, flag string) string {
	for own := true; ; own = false {
		for _, line := range lines {
			if symbolOf(line) != command+"."+flag {
				continue
			}
			kind := kindOf(line)
			name := strings.TrimPrefix(kind, requiredPrefix)
			if name == kindPersistentFlag || own && name == "flag" {
				return kind
			}
		}
		parent := strings.LastIndexByte(command, '/')
		if parent < 0 {
			return ""
		}
		command = command[:parent]
	}
}
