package runner

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"strings"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func runSQLite(ctx context.Context, code string, stdin io.Reader, stdout, stderr io.Writer) int {
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(stderr, "error: empty SQL code")
		return 1
	}

	// Strictly in-memory SQLite inside Wazero WASM: zero host filesystem access!
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		fmt.Fprintf(stderr, "sqlite init error: %v\n", err)
		return 1
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// Disable ATTACH DATABASE so user SQL can never attempt to open any host path
	if _, err := db.ExecContext(ctx, "PRAGMA trusted_schema = OFF;"); err != nil {
		fmt.Fprintf(stderr, "sqlite pragma error: %v\n", err)
		return 1
	}

	// Optionally expose stdin lines via a temp table `stdin_lines(line_no, line)` when stdin is non-empty
	stdinBytes, _ := io.ReadAll(io.LimitReader(stdin, 2*1024*1024))
	if len(stdinBytes) > 0 {
		if _, err := db.ExecContext(ctx, `CREATE TEMP TABLE stdin_lines (line_no INTEGER PRIMARY KEY, line TEXT);`); err == nil {
			rawLines := strings.Split(strings.TrimSuffix(string(stdinBytes), "\n"), "\n")
			for i, ln := range rawLines {
				_, _ = db.ExecContext(ctx, `INSERT INTO stdin_lines(line_no, line) VALUES (?, ?);`, i+1, strings.TrimSuffix(ln, "\r"))
			}
		}
	}

	stmts := splitSQLStatements(code)
	if len(stmts) == 0 {
		fmt.Fprintln(stderr, "error: no SQL statements found")
		return 1
	}

	printedResultSets := 0
	var totalAffected int64
	executed := 0

	for idx, stmt := range stmts {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "execution timed out")
			return 124
		}
		upper := strings.ToUpper(strings.TrimSpace(stripLeadingSQLComments(stmt)))
		if strings.HasPrefix(upper, "ATTACH") {
			fmt.Fprintln(stderr, "sandbox error: ATTACH DATABASE is blocked in in-memory SQL sandbox")
			return 1
		}

		isQuery := strings.HasPrefix(upper, "SELECT") ||
			strings.HasPrefix(upper, "WITH") ||
			strings.HasPrefix(upper, "VALUES") ||
			strings.HasPrefix(upper, "PRAGMA") ||
			strings.HasPrefix(upper, "EXPLAIN") ||
			strings.Contains(upper, " RETURNING ")

		if isQuery {
			rows, err := db.QueryContext(ctx, stmt)
			if err != nil {
				if ctx.Err() != nil {
					fmt.Fprintln(stderr, "execution timed out")
					return 124
				}
				fmt.Fprintf(stderr, "SQL error (statement %d): %v\n", idx+1, err)
				return 1
			}
			cols, err := rows.Columns()
			if err != nil {
				rows.Close()
				fmt.Fprintf(stderr, "SQL error (statement %d): %v\n", idx+1, err)
				return 1
			}
			if len(cols) > 0 {
				if printedResultSets > 0 {
					fmt.Fprintln(stdout)
				}
				if err := printSQLTable(rows, cols, stdout); err != nil {
					rows.Close()
					fmt.Fprintf(stderr, "SQL read error: %v\n", err)
					return 1
				}
				printedResultSets++
			}
			rows.Close()
			executed++
		} else {
			res, err := db.ExecContext(ctx, stmt)
			if err != nil {
				if ctx.Err() != nil {
					fmt.Fprintln(stderr, "execution timed out")
					return 124
				}
				fmt.Fprintf(stderr, "SQL error (statement %d): %v\n", idx+1, err)
				return 1
			}
			if n, err := res.RowsAffected(); err == nil {
				totalAffected += n
			}
			executed++
		}
	}

	if printedResultSets == 0 {
		fmt.Fprintf(stdout, "OK (%d statement(s), %d row(s) affected)\n", executed, totalAffected)
	}
	return 0
}

func printSQLTable(rows *sql.Rows, cols []string, out io.Writer) error {
	widths := make([]int, len(cols))
	for i, c := range cols {
		widths[i] = len(c)
	}

	var grid [][]string
	rawVals := make([]any, len(cols))
	scanArgs := make([]any, len(cols))
	for i := range rawVals {
		scanArgs[i] = &rawVals[i]
	}

	for rows.Next() {
		if err := rows.Scan(scanArgs...); err != nil {
			return err
		}
		rowStrs := make([]string, len(cols))
		for i, v := range rawVals {
			s := formatSQLCell(v)
			rowStrs[i] = s
			if len(s) > widths[i] {
				widths[i] = len(s)
			}
		}
		grid = append(grid, rowStrs)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	writeRow := func(cells []string) {
		for i, c := range cells {
			if i > 0 {
				fmt.Fprint(out, " | ")
			}
			fmt.Fprintf(out, "%-*s", widths[i], c)
		}
		fmt.Fprintln(out)
	}

	writeRow(cols)
	for i, w := range widths {
		if i > 0 {
			fmt.Fprint(out, "-+-")
		}
		fmt.Fprint(out, strings.Repeat("-", w))
	}
	fmt.Fprintln(out)
	for _, r := range grid {
		writeRow(r)
	}
	return nil
}

func formatSQLCell(v any) string {
	switch val := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		return string(val)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func stripLeadingSQLComments(s string) string {
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "--") {
			if nl := strings.IndexByte(s, '\n'); nl >= 0 {
				s = s[nl+1:]
				continue
			}
			return ""
		}
		if strings.HasPrefix(s, "/*") {
			if end := strings.Index(s[2:], "*/"); end >= 0 {
				s = s[2+end+2:]
				continue
			}
			return ""
		}
		return s
	}
}

func splitSQLStatements(src string) []string {
	var stmts []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	inLineComment := false
	inBlockComment := false
	beginDepth := 0

	n := len(src)
	for i := 0; i < n; i++ {
		ch := src[i]
		next := byte(0)
		if i+1 < n {
			next = src[i+1]
		}

		if inLineComment {
			cur.WriteByte(ch)
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			cur.WriteByte(ch)
			if ch == '*' && next == '/' {
				cur.WriteByte(next)
				i++
				inBlockComment = false
			}
			continue
		}
		if inSingle {
			cur.WriteByte(ch)
			if ch == '\'' {
				if next == '\'' {
					cur.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			cur.WriteByte(ch)
			if ch == '"' {
				if next == '"' {
					cur.WriteByte(next)
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}

		if ch == '-' && next == '-' {
			cur.WriteByte(ch)
			cur.WriteByte(next)
			i++
			inLineComment = true
			continue
		}
		if ch == '/' && next == '*' {
			cur.WriteByte(ch)
			cur.WriteByte(next)
			i++
			inBlockComment = true
			continue
		}
		if ch == '\'' {
			inSingle = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			cur.WriteByte(ch)
			continue
		}

		// Track BEGIN ... END blocks (triggers) so inner semicolons don't split prematurely
		if isWordStart(src, i) {
			if matchKeywordAt(src, i, "BEGIN") {
				beginDepth++
			} else if matchKeywordAt(src, i, "END") && beginDepth > 0 {
				beginDepth--
			}
		}

		if ch == ';' && beginDepth == 0 {
			s := strings.TrimSpace(cur.String())
			if s != "" && stripLeadingSQLComments(s) != "" {
				stmts = append(stmts, s)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if s := strings.TrimSpace(cur.String()); s != "" && stripLeadingSQLComments(s) != "" {
		stmts = append(stmts, s)
	}
	return stmts
}

func isWordStart(s string, i int) bool {
	if i == 0 {
		return true
	}
	p := s[i-1]
	return !((p >= 'a' && p <= 'z') || (p >= 'A' && p <= 'Z') || (p >= '0' && p <= '9') || p == '_')
}

func matchKeywordAt(s string, i int, kw string) bool {
	if i+len(kw) > len(s) {
		return false
	}
	if !strings.EqualFold(s[i:i+len(kw)], kw) {
		return false
	}
	if i+len(kw) < len(s) {
		nxt := s[i+len(kw)]
		if (nxt >= 'a' && nxt <= 'z') || (nxt >= 'A' && nxt <= 'Z') || (nxt >= '0' && nxt <= '9') || nxt == '_' {
			return false
		}
	}
	return true
}
