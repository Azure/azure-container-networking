package common

import (
	"flag"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseArgsCompatibility(t *testing.T) {
	prevArgs, prevFlags, prevList := os.Args, flag.CommandLine, argList
	t.Cleanup(func() {
		os.Args, flag.CommandLine, argList = prevArgs, prevFlags, prevList
	})
	flag.CommandLine = flag.NewFlagSet("test", flag.ContinueOnError)
	external := flag.String("external", "", "")
	os.Args = []string{"test", "-level", "bad", "--l=DEBUG", "-enabled=F", "-interval", "invalid", "-external", "value"}
	args := ArgumentList{
		{Name: "level", Shorthand: "l", Type: "int", DefaultValue: "info", ValueMap: map[string]any{"info": 0, "debug": 2}},
		{Name: "enabled", Shorthand: "en", Type: "bool", DefaultValue: true},
		{Name: "interval", Shorthand: "i", Type: "int", DefaultValue: "5"},
	}
	ParseArgs(&args, func() {})
	require.Equal(t, 2, GetArg("level"))
	require.Equal(t, false, GetArg("enabled"))
	require.Equal(t, 0, GetArg("interval"))
	require.Equal(t, "value", *external)
}
