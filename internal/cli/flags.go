// Package cli preserves the Go flag syntax that CNS and CNI deployments use.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// New creates a flag-only command. Do not dispatch subcommands or enable completion.
func New(printVersion func()) *cobra.Command {
	cmd := &cobra.Command{Use: os.Args[0], SilenceUsage: true, SilenceErrors: true}
	cmd.Flags().SortFlags = false
	cmd.Flags().SetInterspersed(false)
	cmd.SetHelpFunc(func(cmd *cobra.Command, _ []string) {
		printVersion()
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "\nUsage: %v [OPTIONS]\n\nOptions:\n", cmd.Use)
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			alias := f.Annotations["alias"]
			if len(alias) == 0 {
				return
			}
			left := fmt.Sprintf("  -%s, --%s", alias[0], f.Name)
			right := f.Usage
			if values := f.Annotations["choices"]; values != nil {
				left += "=" + f.DefValue
				right += " {" + strings.Join(values, ",") + "}"
			}
			fmt.Fprintf(out, "%-30s %s\n", left, right)
		})
		fmt.Fprintf(out, "%-30s %s\n", "  -h, --help", "Print usage information")
	})
	return cmd
}

// String accepts an optional set of values. Only the last occurrence is validated.
func String(fs *pflag.FlagSet, name, alias, value, usage string, choices ...string) *string {
	p := fs.String(name, value, usage)
	addAlias(fs, name, alias, choices)
	return p
}

func Bool(fs *pflag.FlagSet, name, alias string, value bool, usage string) *bool {
	p := fs.Bool(name, value, usage)
	addAlias(fs, name, alias, nil)
	return p
}

// Go aliases accept both dash forms and can contain several characters.
// Share the pflag value so that mixed aliases preserve argument order.
func addAlias(fs *pflag.FlagSet, name, alias string, choices []string) {
	f := fs.Lookup(name)
	f.Annotations = map[string][]string{"alias": {alias}, "choices": choices}
	fs.AddFlag(&pflag.Flag{Name: alias, Value: f.Value, NoOptDefVal: f.NoOptDefVal, Hidden: true})
}

// ParseOrExit preserves the original output streams and exit codes.
func ParseOrExit(cmd *cobra.Command) {
	// Libraries can register Go flags such as kubeconfig.
	cmd.Flags().AddGoFlagSet(flag.CommandLine)
	if err := Parse(cmd, os.Args[1:]); err != nil {
		code := 2
		switch {
		case errors.Is(err, pflag.ErrHelp):
			code = 0
		case errors.Is(err, errChoice):
			code = 1
		default:
			cmd.PrintErrln(err)
		}
		cmd.HelpFunc()(cmd, nil)
		os.Exit(code)
	}
}

var errChoice = errors.New("cli: invalid choice")

// parseError keeps the Go flag messages while preserving the underlying pflag error.
type parseError struct {
	cause  error
	syntax string
}

func (e *parseError) Unwrap() error { return e.cause }

func (e *parseError) Error() string {
	if unknown, ok := errors.AsType[*pflag.NotExistError](e.cause); ok {
		return "flag provided but not defined: -" + unknown.GetSpecifiedName()
	}
	if missing, ok := errors.AsType[*pflag.ValueRequiredError](e.cause); ok {
		return "flag needs an argument: -" + missing.GetSpecifiedName()
	}
	if _, ok := errors.AsType[*pflag.InvalidSyntaxError](e.cause); ok {
		return "bad flag syntax: " + e.syntax
	}
	if invalid, ok := errors.AsType[*pflag.InvalidValueError](e.cause); ok {
		f := invalid.GetFlag()
		if f.NoOptDefVal == "" {
			return fmt.Sprintf("invalid value %q for flag -%s: %v", invalid.GetValue(), f.Name, invalid.Unwrap())
		}
		return fmt.Sprintf("invalid boolean value %q for -%s: parse error", invalid.GetValue(), f.Name)
	}
	return e.cause.Error()
}

// Parse uses Cobra's flag parser without its built-in help or version commands.
func Parse(cmd *cobra.Command, args []string) error {
	fs := cmd.Flags()
	args = slices.Clone(args)
	var syntax string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "--") {
			args[i] = "-" + arg
		}
		name, _, inline := strings.Cut(args[i][2:], "=")
		f := fs.Lookup(name)
		if f == nil && (name == "h" || name == "help") {
			// Go stops at help, even for -h=false.
			args[i] = "--help"
			break
		}
		if f == nil {
			syntax = arg
			break
		}
		if !inline && f.NoOptDefVal == "" {
			i++ // A value can start with a dash.
		}
	}
	if err := cmd.ParseFlags(args); err != nil {
		return &parseError{cause: err, syntax: syntax}
	}

	var err error
	fs.VisitAll(func(f *pflag.Flag) {
		alias := f.Annotations["alias"]
		if err != nil || len(alias) == 0 {
			return
		}
		f.Changed = f.Changed || fs.Changed(alias[0])
		if choices := f.Annotations["choices"]; choices != nil {
			value := strings.ToLower(f.Value.String())
			if !slices.Contains(choices, value) {
				fmt.Fprintf(cmd.OutOrStdout(), "Invalid value '%s' for argument '%s'.\n\n", value, f.Name)
				err = errChoice
				return
			}
			if setErr := f.Value.Set(value); setErr != nil {
				err = fmt.Errorf("normalize flag -%s: %w", f.Name, setErr)
			}
		}
	})
	return err
}
