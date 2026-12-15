//go:build windows && compose

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/quasidock/runwhp/internal/compose"
	"github.com/quasidock/runwhp/internal/vmm"
)

var errCancelled = errors.New("operation cancelled by user")

// remoteStack does what Docker Compose does before up or run of a project
// whose first file is oci://, unless yes: asks before going on with what
// it includes from remote sources, says where the project was pulled to,
// and asks before going on with the variables its files interpolate.
func (c *composeCtx) remoteStack(ctx context.Context, yes bool) error {
	oci := c.load.OCI
	if oci == nil || len(c.load.Files) == 0 || !oci.Accept(c.load.Files[0]) {
		return nil
	}
	if !yes && slices.ContainsFunc(oci.Loaded(), func(p string) bool { return !slices.Contains(c.load.Files, p) }) {
		// Docker Compose lists the remote -f files here, not the includes.
		fmt.Fprintln(c.stdout, "\nWarning: This Compose project includes files from remote sources:")
		for _, f := range c.load.Files {
			if oci.Accept(f) {
				fmt.Fprintf(c.stdout, "  - %s\n", f)
			}
		}
		fmt.Fprintln(c.stdout, "\nRemote includes could potentially be malicious. Make sure you trust the source.")
		if !c.confirm("Do you want to continue?", false) {
			return errCancelled
		}
	}
	fmt.Fprintf(c.stdout, "Your compose stack %q is stored in %q\n", c.load.Files[0], c.project.WorkingDir)
	if yes {
		return nil
	}
	vars, err := compose.Variables(ctx, c.load)
	if err != nil {
		return err
	}
	if len(vars) == 0 {
		return nil
	}
	fmt.Fprintln(c.stdout, "\nFound the following variables in configuration:")
	tw := tabwriter.NewWriter(c.stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "VARIABLE\tVALUE\tSOURCE\tREQUIRED\tDEFAULT")
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		v := vars[name]
		value, source := "<unset>", "none"
		if env, ok := os.LookupEnv(name); ok {
			value, source = env, "environment"
		} else if v.DefaultValue != "" {
			value, source = v.DefaultValue, "compose file"
		}
		required := "no"
		if v.Required {
			required = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", name, value, source, required, v.DefaultValue)
	}
	tw.Flush()
	if !c.confirm("\nDo you want to proceed with these variables?", true) {
		return errCancelled
	}
	return nil
}

// confirm asks a question as Docker Compose's prompts do: on a console,
// until answered, with def for an empty answer; otherwise reading a word,
// yes only for y or what strconv.ParseBool takes for true.
func (c *composeCtx) confirm(question string, def bool) bool {
	f, ok := c.stdin.(*os.File)
	if !ok || !vmm.IsTerminal(f) {
		fmt.Fprint(c.stdout, question)
		var answer string
		fmt.Fscanln(c.stdin, &answer)
		return pipeAnswer(answer)
	}
	hint := " [y/N]: "
	if def {
		hint = " [Y/n]: "
	}
	r := bufio.NewReader(c.stdin)
	for {
		fmt.Fprint(c.stdout, question+hint)
		line, err := r.ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "":
			if err == nil || err == io.EOF {
				return def
			}
			return false
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
		if err != nil {
			return false
		}
	}
}

// pipeAnswer is a piped answer as Docker Compose reads one.
func pipeAnswer(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "y" {
		return true
	}
	b, _ := strconv.ParseBool(s)
	return b
}
