// Package accountops owns the jobs-side account operations that are not tied to
// a credential kind: the resource-authorization expiry sweep (plus the
// in-transaction account-health input fanout), the two availability-schedule
// gate syncs (api keys + accounts) and the shared business-database handle for
// those tasks.
//
// The slice mirrors the former backend/src/storage/*
// {resource-authorization-write(-state),api-key-schedule,account-availability-
// schedule}-*.repository.ts entry points. OAuth credential refresh/keepalive
// was removed with the OAuth retirement (PLAN-20261130T030430596Z); nothing in
// this package reads credential material or branches on account kind.
//
// Semantics contract:
//   - sweep threshold: grants with status active/paused and expires_at <= now
//     become expired, batch 20, ordered expires_at/updated_at/id.
//   - sync semantics: due schedule rows are evaluated for the current
//     availability window; only the derived gate column plus the next-check
//     column are advanced, status is never rewritten.
package accountops
