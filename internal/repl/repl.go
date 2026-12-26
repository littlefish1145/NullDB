// Package repl implements NullDB's interactive shell and output formatting.
//
// The REPL is deliberately small. It reads lines, assembles a statement until
// a top-level semicolon, hands the text to the engine, and prints the result.
// It keeps no rows between statements, because the engine never gives it any.
// Backslash commands inspect catalog metadata or switch the output format.
package repl

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"nulldb/internal/catalog"
	"nulldb/internal/engine"
	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// Banner is printed once at the start of every interactive session (and every
// piped session in table format). The slogans are the product; the promises
// are fulfilled by the storage engine.
const Banner = `NullDB 0.1.0 - the zero-row relational database
Zero data. Zero problems.
Nothing to store. Nothing to lose.
Type \? for help, \q to quit.`

// Prompt and ContinuationPrompt are the default prompt strings.
const (
	Prompt             = "nulldb>"
	ContinuationPrompt = "nulldb->"
)

// HelpText is printed by \?.
const HelpText = `NullDB backslash commands:
  \?                    show this help
  \q                    quit
  \dt                   list tables (all of them empty)
  \d [table]            describe a table, or list tables when no name is given
  \di                   list indexes (all over zero rows)
  \format [table|json]  show or change the output format
SQL statements end with a semicolon. INSERT is parsed and validated, then
refused with "Data detected." UPDATE and DELETE succeed on zero rows.`

// RunScript executes zero or more SQL statements against db and prints every
// result, followed by the first error if execution stopped early. It returns
// that error so callers (-c, -f) can set a non-zero exit status. The REPL
// ignores the return value because a shell survives its errors.
func (o *Output) RunScript(ctx context.Context, db *engine.DB, sql string) error {
	results, err := db.ExecuteScript(ctx, sql)
	for _, res := range results {
		o.PrintResult(res)
	}
	if err != nil {
		o.PrintError(err)
		return err
	}
	return nil
}

// InputComplete reports whether s holds at least one complete statement: a
// top-level semicolon outside quotes and comments, followed only by
// whitespace or comments. Backslash commands are complete once they end in a
// newline.
func InputComplete(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "\\") {
		return strings.Contains(s, "\n")
	}
	i, n := 0, len(s)
	complete := false
	for i < n {
		c := s[i]
		switch {
		case c == '\'':
			i++
			for i < n {
				if s[i] == '\'' {
					if i+1 < n && s[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case c == '"':
			i++
			for i < n {
				if s[i] == '"' {
					if i+1 < n && s[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
		case c == '-' && i+1 < n && s[i+1] == '-':
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && s[i+1] == '*':
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if i+1 < n && s[i] == '/' && s[i+1] == '*' {
					depth++
					i += 2
				} else if i+1 < n && s[i] == '*' && s[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
		case c == ';':
			complete = true
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		default:
			complete = false
			i++
		}
	}
	return complete
}

// Run drives an interactive session over in and out. Banner and prompts are
// printed in table format and suppressed in json format, so a machine can
// pipe statements in and parse exactly one JSON object per line out. It
// returns when the input is exhausted, \q is entered, or reading fails.
func Run(ctx context.Context, db *engine.DB, in io.Reader, out io.Writer, format string) error {
	o := NewOutput(out, format)
	human := o.Format != "json"
	if human {
		fmt.Fprintln(out, Banner)
		fmt.Fprintln(out)
	}
	sc := bufio.NewScanner(in)
	// Statements may be long; give the scanner room for a lot of emptiness.
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var buf strings.Builder
	for {
		if human {
			if buf.Len() == 0 {
				io.WriteString(out, Prompt+" ")
			} else {
				io.WriteString(out, ContinuationPrompt+" ")
			}
		}
		if !sc.Scan() {
			// End of input. A non-empty, non-command buffer is executed as a
			// final statement, with or without its semicolon, which is useful
			// for `echo 'SELECT 1' | nulldb`.
			pending := strings.TrimSpace(buf.String())
			buf.Reset()
			if pending != "" && !strings.HasPrefix(pending, "\\") {
				_ = o.RunScript(ctx, db, pending)
			}
			if human {
				fmt.Fprintln(out)
			}
			break
		}
		line := sc.Text()
		if buf.Len() == 0 {
			t := strings.TrimSpace(line)
			if t == "" {
				continue
			}
			if strings.HasPrefix(t, "\\") {
				if handleMeta(db, o, t) {
					return nil
				}
				continue
			}
		}
		buf.WriteString(line)
		buf.WriteByte('\n')
		if InputComplete(buf.String()) {
			text := buf.String()
			buf.Reset()
			_ = o.RunScript(ctx, db, text)
		}
	}
	return sc.Err()
}

// metaResult builds a transient metadata result. Its rows are computed from
// catalog metadata on the spot and are never stored anywhere, which is the
// only kind of row NullDB ever has.
func metaResult(command, message string, cols []types.Field, rows [][]types.Value) engine.Result {
	if rows == nil {
		rows = [][]types.Value{}
	}
	return engine.Result{
		Kind:     "meta",
		Command:  command,
		RowCount: len(rows),
		Columns:  cols,
		Rows:     rows,
		Message:  message,
	}
}

func field(name string) types.Field { return types.Field{Name: name, Type: types.TypeText} }

func formatGroups(groups [][]string) string {
	parts := make([]string, 0, len(groups))
	for _, g := range groups {
		parts = append(parts, strings.Join(g, ", "))
	}
	return strings.Join(parts, "; ")
}

func unqualify(name string) (string, error) {
	name = strings.Trim(name, `"`)
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		schema := strings.Trim(name[:i], `"`)
		name = strings.Trim(name[i+1:], `"`)
		if schema != "public" {
			return "", errs.Newf(errs.CodeUndefinedTable, "3F000", "schema %q does not exist", schema)
		}
	}
	return name, nil
}

// handleMeta executes one backslash command. It returns true when the session
// should end (\q).
func handleMeta(db *engine.DB, o *Output, line string) bool {
	fields := strings.Fields(line)
	cmd := fields[0]
	cat := db.Catalog()
	switch cmd {
	case `\q`:
		return true

	case `\?`:
		o.PrintResult(engine.Result{Kind: "meta", Command: `\?`, Text: HelpText})

	case `\dt`, `\d`:
		if cmd == `\d` && len(fields) > 1 {
			describeTable(o, cat, fields[1])
			break
		}
		cols := []types.Field{field("table"), field("columns"), field("primary key"), field("unique constraints")}
		rows := make([][]types.Value, 0, len(cat.Tables))
		for _, t := range cat.Tables {
			rows = append(rows, []types.Value{
				types.StringValue(t.Name),
				types.IntValue(int64(len(t.Columns))),
				types.StringValue(strings.Join(t.PrimaryKey, ", ")),
				types.StringValue(formatGroups(t.Uniques)),
			})
		}
		o.PrintResult(metaResult(cmd, fmt.Sprintf("%d table(s); 0 rows total (guaranteed)", len(rows)), cols, rows))

	case `\di`:
		cols := []types.Field{field("name"), field("table"), field("columns"), field("unique"), field("method")}
		rows := make([][]types.Value, 0, len(cat.Indexes))
		for _, idx := range cat.Indexes {
			rows = append(rows, []types.Value{
				types.StringValue(idx.Name),
				types.StringValue(idx.Table),
				types.StringValue(strings.Join(idx.Columns, ", ")),
				types.BoolValue(idx.Unique),
				types.StringValue(idx.Method),
			})
		}
		o.PrintResult(metaResult(cmd, fmt.Sprintf("%d index(es); each indexes 0 rows (height 0)", len(rows)), cols, rows))

	case `\format`:
		if len(fields) == 1 {
			o.PrintResult(metaResult(cmd, "output format: "+o.Format, nil, nil))
			break
		}
		switch fields[1] {
		case "table", "json":
			o.Format = fields[1]
			o.PrintResult(metaResult(cmd, "output format: "+o.Format, nil, nil))
		default:
			o.PrintError(errs.Newf(errs.CodeInvalidArgument, "22023", "unknown output format %q (expected table or json)", fields[1]).WithHint("Try \\format table or \\format json."))
		}

	default:
		o.PrintError(errs.Newf(errs.CodeSyntax, "42601", "invalid command %s", cmd).WithHint(`Try \? for help.`))
	}
	return false
}

// describeTable prints column metadata for one table. The row count is not
// queried; it is known a priori and reported for the operator's comfort.
func describeTable(o *Output, cat *catalog.Catalog, raw string) {
	name, err := unqualify(raw)
	if err != nil {
		o.PrintError(err)
		return
	}
	t := cat.FindTable(name)
	if t == nil {
		o.PrintError(errs.UndefinedTable(name))
		return
	}
	cols := []types.Field{
		field("column"), field("type"), {Name: "not null", Type: types.TypeBoolean},
		field("default"), {Name: "primary key", Type: types.TypeBoolean}, {Name: "unique", Type: types.TypeBoolean},
	}
	rows := make([][]types.Value, 0, len(t.Columns))
	for _, c := range t.Columns {
		def := types.Null
		if c.Default != "" {
			def = types.StringValue(c.Default)
		}
		rows = append(rows, []types.Value{
			types.StringValue(c.Name),
			types.StringValue(c.Type.String()),
			types.BoolValue(c.NotNull),
			def,
			types.BoolValue(c.PrimaryKey),
			types.BoolValue(c.Unique),
		})
	}
	msg := fmt.Sprintf("Table %q - %d column(s), 0 rows (guaranteed by NullDB)", t.Name, len(t.Columns))
	if len(t.PrimaryKey) > 0 {
		msg += "; primary key (" + strings.Join(t.PrimaryKey, ", ") + ")"
	}
	if len(t.Uniques) > 0 {
		msg += "; unique (" + formatGroups(t.Uniques) + ")"
	}
	o.PrintResult(metaResult(`\d`, msg, cols, rows))
}
