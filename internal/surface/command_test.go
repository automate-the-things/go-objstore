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
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// commandTree is a command with a persistent flag, a group in it, and a command
// in the group that takes the flag from the root.
type commandTree struct{ root, group, list *cobra.Command }

func newCommandTree() commandTree {
	tree := commandTree{
		root:  &cobra.Command{Use: "tool"},
		group: &cobra.Command{Use: "policy"},
		list:  &cobra.Command{Use: "list", Run: func(*cobra.Command, []string) {}},
	}
	tree.root.PersistentFlags().StringP("output", "o", "text", "")
	tree.root.PersistentFlags().String("server", "", "")
	tree.group.AddCommand(tree.list)
	tree.root.AddCommand(tree.group)
	return tree
}

// TestCommandInheritedFlags changes what a command does with the flags of its
// parents. The lines of the parents stay as they are.
func TestCommandInheritedFlags(t *testing.T) {
	for _, tc := range []struct {
		name         string
		change       func(tree commandTree)
		line         string
		incompatible bool
	}{
		{
			"another type",
			func(tree commandTree) { tree.list.Flags().BoolP("output", "o", false, "") },
			"tool/policy/list.--output required-override of tool.--output", true,
		},
		{
			"another default",
			func(tree commandTree) { tree.list.Flags().StringP("output", "o", "json", "") },
			"tool/policy/list.--output required-override of tool.--output", true,
		},
		{
			"without the shorthand",
			func(tree commandTree) { tree.list.Flags().String("output", "text", "") },
			"tool/policy/list.--output required-override of tool.--output", true,
		},
		{
			"value no longer taken from the next argument",
			func(tree commandTree) {
				tree.list.Flags().StringP("output", "o", "text", "")
				tree.list.Flags().Lookup("output").NoOptDefVal = "json"
			},
			"tool/policy/list.--output required-override of tool.--output", true,
		},
		{
			"persistent flag of the command",
			func(tree commandTree) { tree.list.PersistentFlags().Bool("server", false, "") },
			"tool/policy/list.--server required-override of tool.--server", true,
		},
		{
			"persistent flag of the group",
			func(tree commandTree) { tree.group.PersistentFlags().Bool("server", false, "") },
			"tool/policy.--server required-override of tool.--server", true,
		},
		{
			"flags not parsed",
			func(tree commandTree) { tree.list.DisableFlagParsing = true },
			"tool/policy/list.flags required-as-arguments", true,
		},
		{
			"the same flag",
			func(tree commandTree) { tree.list.Flags().StringP("output", "o", "text", "") },
			`tool/policy/list.--output flag string = "text"`, false,
		},
		{
			"the same flag with a shorthand",
			func(tree commandTree) { tree.list.Flags().StringP("server", "s", "", "") },
			"tool/policy/list.-s shorthand --server", false,
		},
		{
			"a flag that no parent has",
			func(tree commandTree) { tree.list.Flags().Bool("long", false, "") },
			`tool/policy/list.--long flag bool = "false"`, false,
		},
		{
			"a new command with its own form",
			func(tree commandTree) {
				count := &cobra.Command{Use: "count", Run: tree.list.Run}
				count.Flags().Bool("server", false, "")
				tree.root.AddCommand(count)
			},
			"tool/count.--server required-override of tool.--server", false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := newCommandTree()
			tc.change(tree)
			current := Commands(tree.root)
			if !slices.Contains(current, tc.line) {
				t.Errorf("no line %q", tc.line)
			}
			d := CompareLines(Commands(newCommandTree().root), current)
			if d.Incompatible() != tc.incompatible || d.Empty() {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

// TestCommandHelpFlag checks that the help flag has lines like every other
// flag, whether cobra or the command defines it.
func TestCommandHelpFlag(t *testing.T) {
	standard := Commands(newCommandTree().root)
	for _, command := range []string{"tool", "tool/help", "tool/policy", "tool/policy/list"} {
		for _, line := range []string{
			command + `.--help flag bool = "false"`,
			command + `.--help without-value "true"`,
			command + ".-h shorthand --help",
		} {
			if !slices.Contains(standard, line) {
				t.Errorf("no line %q", line)
			}
		}
	}

	for _, tc := range []struct {
		name    string
		change  func(tree commandTree)
		removed string
	}{
		{
			"without the shorthand",
			func(tree commandTree) { tree.list.Flags().Bool("help", false, "") },
			"tool/policy/list.-h shorthand --help",
		},
		{
			"another type",
			func(tree commandTree) { tree.list.Flags().StringP("help", "h", "", "") },
			`tool/policy/list.--help flag bool = "false"`,
		},
		{
			"value required",
			func(tree commandTree) { tree.list.Flags().StringP("help", "h", "", "") },
			`tool/policy/list.--help without-value "true"`,
		},
		{
			"shorthand of another flag",
			func(tree commandTree) {
				tree.list.Flags().Bool("help", false, "")
				tree.list.Flags().BoolP("human", "h", false, "")
			},
			"tool/policy/list.-h shorthand --help",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := newCommandTree()
			tc.change(tree)
			if d := CompareCommands(standard, Commands(tree.root)); !slices.Contains(d.Removed, tc.removed) {
				t.Errorf("the line %q is not removed:\n%s", tc.removed, d)
			}
		})
	}
}

// TestCommandNearestParent gives a group the flag of the root in another form.
// A command in the group takes the form of the group.
func TestCommandNearestParent(t *testing.T) {
	list := func(own bool) []string {
		tree := newCommandTree()
		tree.group.PersistentFlags().Bool("server", false, "")
		if own {
			tree.list.Flags().Bool("server", false, "")
		}
		return Commands(tree.root)
	}
	if d := CompareLines(list(false), list(true)); d.Incompatible() || d.Empty() {
		t.Errorf("the form of the group is not the one that counts:\n%s", d)
	}
}

// TestCommandFlagGroups changes the flag groups of a command. The flags --type
// and --encoding of the command and --server of the root exist before.
func TestCommandFlagGroups(t *testing.T) {
	type change func(tree commandTree)
	put := func(tree commandTree) *cobra.Command {
		tree.list.Flags().String("type", "", "")
		tree.list.Flags().String("encoding", "", "")
		return tree.list
	}
	existing := func(tree commandTree) { put(tree) }
	exclusive := func(flags ...string) change {
		return func(tree commandTree) { put(tree).MarkFlagsMutuallyExclusive(flags...) }
	}
	together := func(flags ...string) change {
		return func(tree commandTree) { put(tree).MarkFlagsRequiredTogether(flags...) }
	}
	oneOf := func(flags ...string) change {
		return func(tree commandTree) { put(tree).MarkFlagsOneRequired(flags...) }
	}
	// with runs the change of a command that has the new flags too.
	with := func(c change, flags ...string) change {
		return func(tree commandTree) {
			for _, name := range flags {
				tree.list.Flags().String(name, "", "")
			}
			c(tree)
		}
	}
	const symbol = "tool/policy/list.flags "
	for _, tc := range []struct {
		name         string
		old, current change
		lines        []string
		incompatible bool
	}{
		{
			"exclusive", existing, exclusive("type", "encoding"),
			[]string{"required-exclusion --encoding --type"}, true,
		},
		{
			"exclusive with a flag of the root", existing, exclusive("type", "server"),
			[]string{"required-exclusion --server --type"}, true,
		},
		{
			"exclusive with a new flag", existing, with(exclusive("type", "raw"), "raw"),
			[]string{"required-exclusion --raw --type"}, false,
		},
		{
			"a new flag in an exclusive group", exclusive("type", "encoding"),
			with(exclusive("type", "encoding", "raw"), "raw"),
			[]string{
				"required-exclusion --encoding --raw", "required-exclusion --encoding --type",
				"required-exclusion --raw --type",
			}, false,
		},
		{"no longer exclusive", exclusive("type", "encoding"), existing, nil, false},
		{
			"together", existing, together("type", "encoding"),
			[]string{"required-together --encoding --type"}, true,
		},
		{
			"an existing flag that needs a new one", existing, with(together("type", "raw"), "raw"),
			[]string{"required-together --raw --type"}, true,
		},
		{
			"two new flags together", existing, with(together("raw", "size"), "raw", "size"),
			[]string{"required-together --raw --size"}, false,
		},
		{
			"one of", existing, oneOf("type", "encoding"),
			[]string{"required-one-of --encoding --type"}, true,
		},
		{
			"one of two new flags", existing, with(oneOf("raw", "size"), "raw", "size"),
			[]string{"required-one-of --raw --size"}, true,
		},
		{
			"one more flag to choose from", oneOf("type", "encoding"), with(oneOf("type", "encoding", "raw"), "raw"),
			[]string{"required-one-of --encoding --raw --type"}, false,
		},
		{
			"one flag less to choose from", oneOf("type", "encoding", "server"), oneOf("type", "encoding"),
			[]string{"required-one-of --encoding --type"}, true,
		},
		{
			"another flag instead of a required one",
			func(tree commandTree) {
				if err := put(tree).MarkFlagRequired("type"); err != nil {
					t.Fatal(err)
				}
			},
			oneOf("type", "encoding"),
			[]string{"required-one-of --encoding --type"}, false,
		},
		{
			"a command that did not run before",
			func(tree commandTree) {
				existing(tree)
				tree.list.Run = nil
			},
			exclusive("type", "encoding"),
			[]string{"required-exclusion --encoding --type"}, false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(c change) []string {
				tree := newCommandTree()
				c(tree)
				return Commands(tree.root)
			}
			current := list(tc.current)
			var got []string
			for _, line := range current {
				if group, ok := strings.CutPrefix(line, symbol); ok {
					got = append(got, group)
				}
			}
			if !slices.Equal(got, tc.lines) {
				t.Errorf("groups = %q, want %q", got, tc.lines)
			}
			d := CompareCommands(list(tc.old), current)
			if d.Incompatible() != tc.incompatible || d.Empty() || d.String() == "" {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

// TestCommandInheritedGroup makes two flags of the root exclusive. Each command
// that runs refuses them, and a group whose flags a command lacks is left out.
func TestCommandInheritedGroup(t *testing.T) {
	tree := newCommandTree()
	tree.root.MarkFlagsMutuallyExclusive("output", "server")
	tree.list.Flags().Bool("long", false, "")
	tree.list.MarkFlagsMutuallyExclusive("long", "server")
	tree.root.AddCommand(&cobra.Command{Use: "count", Run: tree.list.Run})
	var got []string
	for _, line := range Commands(tree.root) {
		// These two commands belong to cobra.
		if kindOf(line) == kindExclusion && !strings.HasPrefix(line, "tool/help") &&
			!strings.HasPrefix(line, "tool/completion") {
			got = append(got, line)
		}
	}
	want := []string{
		"tool/count.flags required-exclusion --output --server",
		"tool/policy/list.flags required-exclusion --long --server",
		"tool/policy/list.flags required-exclusion --output --server",
	}
	if !slices.Equal(got, want) {
		t.Errorf("groups = %q, want %q", got, want)
	}
}

// TestCommandGuardFrozen imposes a flag group on existing flags in a repository
// with a frozen version. Neither the check nor an update accepts it.
func TestCommandGuardFrozen(t *testing.T) {
	list := func(exclusive bool) *cobra.Command {
		tree := newCommandTree()
		if exclusive {
			tree.list.MarkFlagsMutuallyExclusive("output", "server")
		}
		return tree.root
	}
	committed := CommandGuard("command", list(false)).Current
	changed := CommandGuard("command", list(true))
	root := guardTree(t, "1.2.0", CommandFile, committed)
	for _, update := range []bool{false, true} {
		if err := changed.Run(root, update); !errors.Is(err, errIncompatible) {
			t.Errorf("update %v: err = %v, want %v", update, err, errIncompatible)
		}
	}
	if _, err := changed.Compare([]byte("no end of line")); err == nil {
		t.Error("a malformed baseline is accepted")
	}
}
