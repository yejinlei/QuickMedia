package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite"
)

// Driver identifies the underlying SQL database engine.
type Driver string

const (
	DriverSQLite Driver = "sqlite"
	DriverMySQL  Driver = "mysql" // Compatible with MySQL 8+, TiDB, MariaDB, OceanBase
)

type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"` // admin | operator | viewer
	CreatedAt    time.Time `json:"created_at"`
}

type Node struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Endpoint   string    `json:"endpoint"` // e.g. http://127.0.0.1:8080
	AdminToken string    `json:"admin_token,omitempty"`
	Region     string    `json:"region"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"created_at"`
}

type MetricSnapshot struct {
	ID             int64     `json:"id"`
	NodeID         int64     `json:"node_id"`
	Online         bool      `json:"online"`
	ActivePaths    int       `json:"active_paths"`
	TotalViewers   int       `json:"total_viewers"`
	BytesIn        int64     `json:"bytes_in"`
	DroppedUnits   int64     `json:"dropped_units"`
	DiskWatermark  float64   `json:"disk_watermark"`
	CollectedAt    time.Time `json:"collected_at"`
}

type Alert struct {
	ID        int64     `json:"id"`
	NodeID    int64     `json:"node_id"`
	NodeName  string    `json:"node_name"`
	Level     string    `json:"level"` // info | warn | critical
	Message   string    `json:"message"`
	Resolved  bool      `json:"resolved"`
	CreatedAt time.Time `json:"created_at"`
}

type AuditLog struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

type Store struct {
	db     *sql.DB
	driver Driver
	mu     sync.Mutex // serializes writes for SQLite single-writer safety
}

// Open connects to either SQLite (pure Go, CGO_ENABLED=0) or MySQL/TiDB.
func Open(driver Driver, dsn string) (*Store, error) {
	var sqlDriver string
	switch driver {
	case DriverSQLite, "":
		driver = DriverSQLite
		sqlDriver = "sqlite"
		if dsn == "" {
			dsn = "./qm-console.db"
		}
	case DriverMySQL:
		sqlDriver = "mysql"
		if dsn == "" {
			return nil, fmt.Errorf("mysql dsn is required (e.g. user:pass@tcp(127.0.0.1:4000)/qm_console?parseTime=true)")
		}
		if !strings.Contains(dsn, "parseTime=") {
			if strings.Contains(dsn, "?") {
				dsn += "&parseTime=true"
			} else {
				dsn += "?parseTime=true"
			}
		}
	default:
		return nil, fmt.Errorf("unsupported db driver %q (use sqlite or mysql)", driver)
	}

	db, err := sql.Open(sqlDriver, dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", driver, err)
	}
	if driver == DriverSQLite {
		db.SetMaxOpenConns(1)
		_, _ = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`)
	} else {
		db.SetMaxOpenConns(20)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(5 * time.Minute)
	}

	s := &Store{db: db, driver: driver}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Driver() Driver { return s.driver }

func (s *Store) migrate(ctx context.Context) error {
	autoInc := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if s.driver == DriverMySQL {
		autoInc = "BIGINT PRIMARY KEY AUTO_INCREMENT"
	}

	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS users (
			id %s,
			username VARCHAR(64) NOT NULL UNIQUE,
			password_hash VARCHAR(255) NOT NULL,
			role VARCHAR(32) NOT NULL DEFAULT 'viewer',
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`, autoInc),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS nodes (
			id %s,
			name VARCHAR(128) NOT NULL UNIQUE,
			endpoint VARCHAR(255) NOT NULL,
			admin_token VARCHAR(255) NOT NULL DEFAULT '',
			region VARCHAR(64) NOT NULL DEFAULT 'default',
			enabled BOOLEAN NOT NULL DEFAULT TRUE,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`, autoInc),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS metric_snapshots (
			id %s,
			node_id BIGINT NOT NULL,
			online BOOLEAN NOT NULL,
			active_paths INT NOT NULL DEFAULT 0,
			total_viewers INT NOT NULL DEFAULT 0,
			bytes_in BIGINT NOT NULL DEFAULT 0,
			dropped_units BIGINT NOT NULL DEFAULT 0,
			disk_watermark DOUBLE NOT NULL DEFAULT 0,
			collected_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`, autoInc),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS alerts (
			id %s,
			node_id BIGINT NOT NULL DEFAULT 0,
			node_name VARCHAR(128) NOT NULL DEFAULT '',
			level VARCHAR(16) NOT NULL DEFAULT 'warn',
			message TEXT NOT NULL,
			resolved BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`, autoInc),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS audit_logs (
			id %s,
			username VARCHAR(64) NOT NULL,
			action VARCHAR(64) NOT NULL,
			target VARCHAR(255) NOT NULL DEFAULT '',
			detail TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`, autoInc),
	}

	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	return nil
}

// --- Users ---

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	var u User
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, role, created_at FROM users WHERE username = ?`, username,
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, username, role, created_at FROM users ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) CreateUser(ctx context.Context, username, passwordHash, role string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (username, password_hash, role, created_at) VALUES (?, ?, ?, ?)`,
		username, passwordHash, role, time.Now().UTC(),
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Username: username, Role: role, CreatedAt: time.Now().UTC()}, nil
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	return err
}

// --- Nodes ---

func (s *Store) ListNodes(ctx context.Context) ([]Node, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, endpoint, admin_token, region, enabled, created_at FROM nodes ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Node
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.Name, &n.Endpoint, &n.AdminToken, &n.Region, &n.Enabled, &n.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) GetNode(ctx context.Context, id int64) (*Node, error) {
	var n Node
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, endpoint, admin_token, region, enabled, created_at FROM nodes WHERE id = ?`, id,
	).Scan(&n.ID, &n.Name, &n.Endpoint, &n.AdminToken, &n.Region, &n.Enabled, &n.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

func (s *Store) CreateNode(ctx context.Context, n *Node) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n.Endpoint = strings.TrimRight(n.Endpoint, "/")
	if n.Region == "" {
		n.Region = "default"
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO nodes (name, endpoint, admin_token, region, enabled, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		n.Name, n.Endpoint, n.AdminToken, n.Region, n.Enabled, now,
	)
	if err != nil {
		return err
	}
	n.ID, _ = res.LastInsertId()
	n.CreatedAt = now
	return nil
}

func (s *Store) DeleteNode(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, id)
	return err
}

// --- Metrics ---

func (s *Store) InsertMetric(ctx context.Context, m *MetricSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.CollectedAt.IsZero() {
		m.CollectedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO metric_snapshots (node_id, online, active_paths, total_viewers, bytes_in, dropped_units, disk_watermark, collected_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		m.NodeID, m.Online, m.ActivePaths, m.TotalViewers, m.BytesIn, m.DroppedUnits, m.DiskWatermark, m.CollectedAt,
	)
	return err
}

func (s *Store) RecentMetrics(ctx context.Context, nodeID int64, limit int) ([]MetricSnapshot, error) {
	if limit <= 0 || limit > 500 {
		limit = 60
	}
	var rows *sql.Rows
	var err error
	if nodeID > 0 {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, node_id, online, active_paths, total_viewers, bytes_in, dropped_units, disk_watermark, collected_at
			 FROM metric_snapshots WHERE node_id = ? ORDER BY id DESC LIMIT ?`, nodeID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, node_id, online, active_paths, total_viewers, bytes_in, dropped_units, disk_watermark, collected_at
			 FROM metric_snapshots ORDER BY id DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MetricSnapshot
	for rows.Next() {
		var m MetricSnapshot
		if err := rows.Scan(&m.ID, &m.NodeID, &m.Online, &m.ActivePaths, &m.TotalViewers, &m.BytesIn, &m.DroppedUnits, &m.DiskWatermark, &m.CollectedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	// Reverse to chronological order
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// --- Alerts ---

func (s *Store) AddAlert(ctx context.Context, nodeID int64, nodeName, level, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO alerts (node_id, node_name, level, message, resolved, created_at) VALUES (?, ?, ?, ?, FALSE, ?)`,
		nodeID, nodeName, level, message, time.Now().UTC(),
	)
	return err
}

func (s *Store) ListAlerts(ctx context.Context, limit int) ([]Alert, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, node_id, node_name, level, message, resolved, created_at FROM alerts ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.ID, &a.NodeID, &a.NodeName, &a.Level, &a.Message, &a.Resolved, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) ResolveAlert(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE alerts SET resolved = TRUE WHERE id = ?`, id)
	return err
}

// --- Audit Logs ---

func (s *Store) AddAudit(ctx context.Context, username, action, target, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.ExecContext(ctx,
		`INSERT INTO audit_logs (username, action, target, detail, created_at) VALUES (?, ?, ?, ?, ?)`,
		username, action, target, detail, time.Now().UTC(),
	)
}

func (s *Store) ListAudits(ctx context.Context, limit int) ([]AuditLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, username, action, target, detail, created_at FROM audit_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditLog
	for rows.Next() {
		var a AuditLog
		if err := rows.Scan(&a.ID, &a.Username, &a.Action, &a.Target, &a.Detail, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
