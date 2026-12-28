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
	"slices"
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
