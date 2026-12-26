// Command nulldb is the NullDB command-line client: a REPL, a script runner,
// and a machine-readable JSON interface to a relational database that contains
// no rows.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"nulldb/internal/dena"
	"nulldb/internal/engine"
	"nulldb/internal/repl"
)

const version = "0.1.0"

const usageText = `NullDB - the zero-row relational database

Usage:
  nulldb [flags]

Flags:
  --home DIR           DENA home directory (default $NULLDB_HOME or ~/.nulldb)
  --format FORMAT      output format: table or json (default "table")
  -c, --command SQL    execute SQL and exit
  -f, --file PATH      execute SQL from a file and exit
  --version            print version and exit
  -h, --help           show this help

With no -c or -f, nulldb starts an interactive REPL. In json format the banner
and prompts are suppressed and exactly one JSON object is printed per line.
Results always include ok, kind, command, row_count, columns, and rows; errors
use ok=false, kind="error" and an error object with code and message.
`

func defaultHome() string {
	if h := os.Getenv("NULLDB_HOME"); h != "" {
		return h
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".nulldb")
	}
	return ".nulldb"
}

// expandHome resolves a leading ~ or ~/ in a user-supplied path.
func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if len(path) == 1 {
				return home
			}
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("nulldb", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usageText) }

	home := defaultHome()
	format := "table"
	var command, file string
	var showVersion, showHelp bool
	fs.StringVar(&home, "home", home, "DENA home directory")
	fs.StringVar(&format, "format", format, "output format: table or json")
	fs.StringVar(&command, "c", "", "execute SQL and exit")
	fs.StringVar(&command, "command", "", "execute SQL and exit")
	fs.StringVar(&file, "f", "", "execute SQL from a file and exit")
	fs.StringVar(&file, "file", "", "execute SQL from a file and exit")
	fs.BoolVar(&showVersion, "version", false, "print version and exit")
	fs.BoolVar(&showHelp, "help", false, "show help")
	fs.BoolVar(&showHelp, "h", false, "show help")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if showHelp {
		fmt.Fprint(stdout, usageText)
		return 0
	}
	if showVersion {
		fmt.Fprintf(stdout, "nulldb %s\n", version)
		return 0
	}
	if format != "table" && format != "json" {
		fmt.Fprintf(stderr, "nulldb: invalid --format %q (expected table or json)\n", format)
		return 2
	}
	if command != "" && file != "" {
		fmt.Fprintln(stderr, "nulldb: -c/--command and -f/--file cannot be combined")
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "nulldb: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	home = expandHome(home)

	ctx := context.Background()
	output := repl.NewOutput(stdout, format)
	store, err := dena.Open(ctx, home)
	if err != nil {
		output.PrintError(err)
		return 1
	}
	db, err := engine.Open(ctx, store)
	if err != nil {
		output.PrintError(err)
		return 1
	}
	defer db.Close()

	switch {
	case command != "":
		if err := output.RunScript(ctx, db, command); err != nil {
			return 1
		}
		return 0
	case file != "":
		data, err := os.ReadFile(file)
		if err != nil {
			output.PrintError(fmt.Errorf("cannot read %s: %w", file, err))
			return 1
		}
		if err := output.RunScript(ctx, db, string(data)); err != nil {
			return 1
		}
		return 0
	default:
		if err := repl.Run(ctx, db, stdin, stdout, format); err != nil {
			fmt.Fprintf(stderr, "nulldb: %v\n", err)
			return 1
		}
		return 0
	}
}
