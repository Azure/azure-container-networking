// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package common

import (
	"strconv"

	"github.com/Azure/azure-container-networking/internal/cli"
)

// Argument represents a command line argument.
type Argument struct {
	Name         string
	Shorthand    string
	Description  string
	Type         string
	DefaultValue interface{}
	Value        interface{}
	ValueMap     map[string]interface{}
}

// ArgumentList represents a set of command line arguments.
type ArgumentList []*Argument

var argList *ArgumentList

// ParseArgs parses and validates command line arguments based on rules in the given ArgumentList.
func ParseArgs(args *ArgumentList, usage func()) {
	argList = args
	cmd := cli.New(usage)
	fs := cmd.Flags()
	for _, arg := range *args {
		switch arg.Type {
		case "bool":
			cli.Bool(fs, arg.Name, arg.Shorthand, arg.DefaultValue.(bool), arg.Description)
		case "int", "string":
			var choices []string
			if arg.ValueMap != nil {
				// An empty map rejects every value. A nil map accepts any value.
				choices = make([]string, 0, len(arg.ValueMap))
				for key, value := range arg.ValueMap {
					if value != nil {
						choices = append(choices, key)
					}
				}
			}
			cli.String(fs, arg.Name, arg.Shorthand, arg.DefaultValue.(string), arg.Description, choices...)
		}
	}

	cli.ParseOrExit(cmd)
	for _, arg := range *args {
		switch arg.Type {
		case "bool":
			arg.Value, _ = fs.GetBool(arg.Name)
		case "string":
			arg.Value, _ = fs.GetString(arg.Name)
		case "int":
			value, _ := fs.GetString(arg.Name)
			if arg.ValueMap == nil {
				arg.Value, _ = strconv.Atoi(value)
			} else {
				arg.Value = arg.ValueMap[value]
			}
		}
	}
}

// GetArg returns the parsed value of the given argument.
func GetArg(name string) interface{} {
	for _, arg := range *argList {
		if arg.Name == name {
			return arg.Value
		}
	}
	return nil
}
