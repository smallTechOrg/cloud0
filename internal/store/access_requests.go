package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Access requests (table access_requests, migration 0008): what visitors of
// the public landing page send with "Request access". The owner reviews them
// in the app's Access requests tab; approving only records the decision.

// AccessRequestStatus is the owner's decision on a request.
type AccessRequestStatus string

const (
	AccessRequestNew      AccessRequestStatus = "new"
	AccessRequestApproved AccessRequestStatus = "approved"
	AccessRequestDeclined AccessRequestStatus = "declined"
)

// Valid reports whether s is one of the three stored statuses.
func (s AccessRequestStatus) Valid() bool {
	switch s {
	case AccessRequestNew, AccessRequestApproved, AccessRequestDeclined:
		return true
	}
	return false
}

// AccessRequest is one stored row. IPHash is never sent to clients.
type AccessRequest struct {
	ID        int64               `json:"id"`
	CreatedAt time.Time           `json:"created_at"`
	Name      string              `json:"name"`
	Email     string              `json:"email"`
	Company   *string             `json:"company"`
	Role      *string             `json:"role"`
	Message   *string             `json:"message"`
	IPHash    string              `json:"-"`
	UserAgent *string             `json:"user_agent"`
	Status    AccessRequestStatus `json:"status"`
	HandledAt *time.Time          `json:"handled_at"`
}

// NewAccessRequest is the input to InsertAccessRequest; empty optional
// strings are stored as NULL.
type NewAccessRequest struct {
	CreatedAt time.Time
	Name      string
	Email     string
	Company   string
	Role      string
	Message   string
	IPHash    string
	UserAgent string
}

const accessRequestColumns = `id, created_at, name, email, company, role, message, ip_hash, user_agent, status, handled_at`

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// InsertAccessRequest stores a new request with status "new".
func InsertAccessRequest(ctx context.Context, q Querier, n NewAccessRequest) (AccessRequest, error) {
	switch {
	case n.CreatedAt.IsZero():
		return AccessRequest{}, fmt.Errorf("%w: access request created_at required", ErrInvalidInput)
	case n.Name == "" || n.Email == "":
		return AccessRequest{}, fmt.Errorf("%w: access request name and email required", ErrInvalidInput)
	case n.IPHash == "":
		return AccessRequest{}, fmt.Errorf("%w: access request ip_hash required", ErrInvalidInput)
	}
	id, err := InsertID(ctx, q, `INSERT INTO access_requests (created_at, name, email, company, role, message, ip_hash, user_agent, status)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, FormatTime(n.CreatedAt), n.Name, n.Email, nullIfEmpty(n.Company), nullIfEmpty(n.Role),
		nullIfEmpty(n.Message), n.IPHash, nullIfEmpty(n.UserAgent), string(AccessRequestNew))
	if err != nil {
		return AccessRequest{}, fmt.Errorf("store: insert access request: %w", err)
	}
	return GetAccessRequest(ctx, q, id)
}

func scanAccessRequest(row interface{ Scan(...any) error }) (AccessRequest, error) {
	var a AccessRequest
	var created, status string
	var company, role, message, ua, handled sql.NullString
	if err := row.Scan(&a.ID, &created, &a.Name, &a.Email, &company, &role, &message, &a.IPHash, &ua, &status, &handled); err != nil {
		return AccessRequest{}, err
	}
	t, err := ParseTime(created)
	if err != nil {
		return AccessRequest{}, fmt.Errorf("store: access request %d created_at %q: %w", a.ID, created, err)
	}
	a.CreatedAt = t
	a.Status = AccessRequestStatus(status)
	str := func(n sql.NullString) *string {
		if !n.Valid {
			return nil
		}
		s := n.String
		return &s
	}
	a.Company, a.Role, a.Message, a.UserAgent = str(company), str(role), str(message), str(ua)
	if handled.Valid {
		h, err := ParseTime(handled.String)
		if err != nil {
			return AccessRequest{}, fmt.Errorf("store: access request %d handled_at %q: %w", a.ID, handled.String, err)
		}
		a.HandledAt = &h
	}
	return a, nil
}

// GetAccessRequest returns one request, or ErrNotFound.
func GetAccessRequest(ctx context.Context, q Querier, id int64) (AccessRequest, error) {
	a, err := scanAccessRequest(q.QueryRowContext(ctx, `SELECT `+accessRequestColumns+` FROM access_requests WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return AccessRequest{}, fmt.Errorf("%w: access request %d", ErrNotFound, id)
	}
	if err != nil {
		return AccessRequest{}, fmt.Errorf("store: get access request %d: %w", id, err)
	}
	return a, nil
}

// AccessRequestExistsSince reports whether a request with this email (as
// stored: callers normalise it) was created at or after since.
func AccessRequestExistsSince(ctx context.Context, q Querier, email string, since time.Time) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM access_requests WHERE email = ? AND created_at >= ?`, email, FormatTime(since)).Scan(&n); err != nil {
		return false, fmt.Errorf("store: access request by email: %w", err)
	}
	return n > 0, nil
}

// CountAccessRequestsSince counts the requests created at or after since.
func CountAccessRequestsSince(ctx context.Context, q Querier, since time.Time) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM access_requests WHERE created_at >= ?`, FormatTime(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count access requests: %w", err)
	}
	return n, nil
}

// ListAccessRequests returns up to limit requests, newest first (by id),
// optionally only those with status, and only those with id < beforeID when
// beforeID > 0 (the pagination cursor).
func ListAccessRequests(ctx context.Context, q Querier, status AccessRequestStatus, beforeID int64, limit int) ([]AccessRequest, error) {
	if status != "" && !status.Valid() {
		return nil, fmt.Errorf("%w: access request status %q", ErrInvalidInput, status)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("%w: limit must be positive", ErrInvalidInput)
	}
	query := `SELECT ` + accessRequestColumns + ` FROM access_requests WHERE 1 = 1`
	var args []any
	if status != "" {
		query += ` AND status = ?`
		args = append(args, string(status))
	}
	if beforeID > 0 {
		query += ` AND id < ?`
		args = append(args, beforeID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list access requests: %w", err)
	}
	defer rows.Close()
	out := []AccessRequest{}
	for rows.Next() {
		a, err := scanAccessRequest(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan access request: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AccessRequestCounts returns the number of requests per status (every
// status present, zero when none).
func AccessRequestCounts(ctx context.Context, q Querier) (map[AccessRequestStatus]int, error) {
	out := map[AccessRequestStatus]int{AccessRequestNew: 0, AccessRequestApproved: 0, AccessRequestDeclined: 0}
	rows, err := q.QueryContext(ctx, `SELECT status, COUNT(*) FROM access_requests GROUP BY status`)
	if err != nil {
		return nil, fmt.Errorf("store: count access requests by status: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[AccessRequestStatus(s)] = n
	}
	return out, rows.Err()
}

// SetAccessRequestStatus records the owner's decision: handled_at is now for
// approved/declined and cleared when the request goes back to "new".
func SetAccessRequestStatus(ctx context.Context, q Querier, id int64, status AccessRequestStatus, now time.Time) (AccessRequest, error) {
	if !status.Valid() {
		return AccessRequest{}, fmt.Errorf("%w: access request status %q", ErrInvalidInput, status)
	}
	var handled any
	if status != AccessRequestNew {
		handled = FormatTime(now)
	}
	res, err := q.ExecContext(ctx, `UPDATE access_requests SET status = ?, handled_at = ? WHERE id = ?`, string(status), handled, id)
	if err != nil {
		return AccessRequest{}, fmt.Errorf("store: update access request %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return AccessRequest{}, fmt.Errorf("%w: access request %d", ErrNotFound, id)
	}
	return GetAccessRequest(ctx, q, id)
}
