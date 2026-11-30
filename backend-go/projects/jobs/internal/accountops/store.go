// Package accountops owns the jobs-side account operations that are not tied to
// a credential kind: the two availability-schedule gate syncs (api keys +
// accounts), the resource-authorization expiry sweep with its health-input
// fanout, and the shared business-database handle used by those tasks.
//
// The package was split out of the former oauthrefresh package when OAuth
// accounts were retired (PLAN-20261130T030430596Z). The tasks below are
// account-kind agnostic: they operate on API-key accounts and on API keys, and
// never read credential material.
package accountops

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// AccountStateVersionBumper / APIKeyStateVersionBumper are the runtime-state
// version fences (B3/B4): after a gate transaction commits the shared sequence
// is advanced so the gateway runtime cache reloads the PG snapshot on the next
// read. When unwired the existing 60s visibility window is kept.
type AccountStateVersionBumper interface {
	BumpAccountState(ctx context.Context, accountID string) error
}

type APIKeyStateVersionBumper interface {
	BumpAPIKeyState(ctx context.Context, apiKeyID string) error
}

// Store is the business database access for the account-ops job family. It
// never routes gateway traffic and holds no credential secret: the tasks only
// read schedules and write gate columns / grant statuses.
//
// 行以 juhe_business schema 限定，`?` 占位符改写为 $n（PG 唯一形态）。
type Store struct {
	db          *sql.DB
	now         func() time.Time
	accountState AccountStateVersionBumper
	apiKeyState  APIKeyStateVersionBumper
}

// OpenStore wraps an opened database handle. The handle is owned by the caller
// (Close only closes via CloseHandle).
func OpenStore(db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, errors.New("accountops store requires a database")
	}
	return &Store{db: db, now: func() time.Time { return time.Now() }}, nil
}

// WithClock overrides the store clock (tests).
func (s *Store) WithClock(clock func() time.Time) *Store {
	if clock != nil {
		s.now = clock
	}
	return s
}

// SetStateVersionBumpers 注入账户/API Key 运行态版本栅栏写入端口（B3/B4）。
func (s *Store) SetStateVersionBumpers(account AccountStateVersionBumper, apiKey APIKeyStateVersionBumper) {
	s.accountState = account
	s.apiKeyState = apiKey
}

// Close closes the underlying handle.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) table(name string) string {
	return "juhe_business." + name
}

func (s *Store) bind(query string) string {
	var out strings.Builder
	index := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			out.WriteString("$" + itoa(index))
			index++
		} else {
			out.WriteByte(query[i])
		}
	}
	return out.String()
}

// nowISO renders the store clock as Node nowIso().
func (s *Store) nowISO() string { return isoMillis(s.now()) }

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	negative := v < 0
	if negative {
		v = -v
	}
	buffer := [20]byte{}
	position := len(buffer)
	for v > 0 {
		position--
		buffer[position] = byte('0' + v%10)
		v /= 10
	}
	if negative {
		position--
		buffer[position] = '-'
	}
	return string(buffer[position:])
}

func ensureCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
