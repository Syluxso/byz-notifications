package api

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/Syluxso/byz-notifications/schema"
)

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// listTables returns the tables in the notifications schema (GET /api/v1/admin/db/tables).
func (s *Server) listTables(w http.ResponseWriter, r *http.Request) {
	rows, err := s.opts.Store.DB().QueryContext(r.Context(), `
		SELECT table_name
		FROM information_schema.tables
		WHERE table_schema = $1
		ORDER BY table_name`, schema.Name)
	if err != nil {
		s.log.Error("admin db list tables", "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	defer rows.Close()

	tables := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			writeMessage(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	writeJSON(w, http.StatusOK, tables)
}

// tableData is the read-only DB viewer matching Java's DbViewerController:
// GET /api/v1/admin/db/tables/{table}.
func (s *Server) tableData(w http.ResponseWriter, r *http.Request) {
	table := r.PathValue("table")
	if !identRe.MatchString(table) {
		writeMessage(w, http.StatusBadRequest, "Invalid identifier")
		return
	}
	db := s.opts.Store.DB()

	var valid bool
	if err := db.QueryRowContext(r.Context(), `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = $1 AND table_name = $2
		)`, schema.Name, table).Scan(&valid); err != nil {
		s.log.Error("admin db validate table", "table", table, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	if !valid {
		writeMessage(w, http.StatusBadRequest, "Unknown table: "+table)
		return
	}

	colRows, err := db.QueryContext(r.Context(), `
		SELECT column_name
		FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2
		ORDER BY ordinal_position`, schema.Name, table)
	if err != nil {
		s.log.Error("admin db columns", "table", table, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	defer colRows.Close()

	columns := []string{}
	for colRows.Next() {
		var col string
		if err := colRows.Scan(&col); err != nil {
			writeMessage(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		columns = append(columns, col)
	}
	if err := colRows.Err(); err != nil {
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	page := 0
	if n, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && n >= 0 {
		page = n
	}
	size := 100
	if n, err := strconv.Atoi(r.URL.Query().Get("size")); err == nil && n > 0 {
		size = n
		if size > 500 {
			size = 500
		}
	}

	var clauses []string
	var params []any
	addParam := func(cond string, val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		params = append(params, val)
		clauses = append(clauses, fmt.Sprintf(cond, len(params)))
	}

	if table == "notifications" {
		q := r.URL.Query()
		addParam("status = $%d", q.Get("status"))
		addParam("channel = $%d", q.Get("channel"))
		addParam("priority = $%d", q.Get("priority"))
		if src := strings.TrimSpace(q.Get("source")); src != "" {
			params = append(params, "%"+src+"%")
			clauses = append(clauses, fmt.Sprintf("source ILIKE $%d", len(params)))
		}
		addParam("organization_id = $%d::uuid", q.Get("organizationId"))
		addParam("tenant_id = $%d::uuid", q.Get("tenantId"))
		addParam("created_at >= $%d::timestamptz", q.Get("dateFrom"))
		addParam("created_at <= $%d::timestamptz", q.Get("dateTo"))
	}

	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	qualified := schema.Name + `."` + table + `"`

	var total int64
	if err := db.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM "+qualified+where, params...).Scan(&total); err != nil {
		s.log.Error("admin db count", "table", table, "err", err)
		writeMessage(w, http.StatusBadRequest, "Query failed; check the filter values")
		return
	}

	// Cast every column to text so JSON rows match Java's List<List<String>>
	// (with nil for SQL NULL) without losing formatting on UUIDs/JSONB/timestamps.
	selectExprs := make([]string, len(columns))
	for i, c := range columns {
		if !identRe.MatchString(c) {
			writeMessage(w, http.StatusInternalServerError, "Invalid column identifier")
			return
		}
		selectExprs[i] = `"` + c + `"::text`
	}

	if page > math.MaxInt/size {
		writeMessage(w, http.StatusBadRequest, "page out of range")
		return
	}
	rowParams := append(append([]any{}, params...), size, page*size)
	orderBy := resolveOrderBy(columns)
	query := fmt.Sprintf("SELECT %s FROM %s%s%s LIMIT $%d OFFSET $%d",
		strings.Join(selectExprs, ", "), qualified, where, orderBy, len(params)+1, len(params)+2)

	dataRows, err := db.QueryContext(r.Context(), query, rowParams...)
	if err != nil {
		s.log.Error("admin db rows", "table", table, "err", err)
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	defer dataRows.Close()

	rows := [][]*string{}
	for dataRows.Next() {
		ptrs := make([]*string, len(columns))
		dest := make([]any, len(columns))
		for i := range ptrs {
			dest[i] = &ptrs[i]
		}
		if err := dataRows.Scan(dest...); err != nil {
			writeMessage(w, http.StatusInternalServerError, "Internal server error")
			return
		}
		rows = append(rows, ptrs)
	}
	if err := dataRows.Err(); err != nil {
		writeMessage(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"columns": columns,
		"rows":    rows,
		"total":   total,
		"page":    page,
		"size":    size,
	})
}

func resolveOrderBy(columns []string) string {
	candidates := []string{
		"created_at", "updated_at", "processed_at", "installed_on",
		"installed_rank", "event_id", "id",
	}
	for _, want := range candidates {
		for _, col := range columns {
			if strings.EqualFold(col, want) && identRe.MatchString(col) {
				return ` ORDER BY "` + col + `" DESC`
			}
		}
	}
	return ""
}
