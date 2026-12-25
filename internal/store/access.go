package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// ErrCodeNotValid means the code was used, replaced or is too old.
var ErrCodeNotValid = errors.New("the code was already used, replaced or is over 7 days old; make another with new-code")

// ErrKeyExists means the site has a key that still works.
var ErrKeyExists = errors.New("the site already has a key; use -replace to cancel it and get another")

// ErrKeyLost means the connection broke before the database confirmed the new key.
var ErrKeyLost = errors.New("the connection broke, so the new key may exist but is lost; " +
	"run issue-key -replace again, for someone else's site with another code from new-code")

// ErrNoKey means the site has no key to cancel.
var ErrNoKey = errors.New("the site has no key")

// ErrOwnSite means the site belongs to the operator, whose sites need no ownership check.
var ErrOwnSite = errors.New("this is your own site, which needs no code")

// ReplaceCode makes a new verification code valid and the old one useless, and returns the site's origin. The
// site's state stays.
func (s *Store) ReplaceCode(ctx context.Context, siteID string, codeHash []byte) (origin string, err error) {
	err = s.pool.QueryRow(ctx, `
		UPDATE sites SET verify_code_hash = $2, verify_code_created_at = now()
		WHERE site_id = $1 AND NOT own_site
		RETURNING origin`, siteID, codeHash).Scan(&origin)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM sites WHERE site_id = $1)`, siteID).Scan(&exists); err != nil {
			return "", fmt.Errorf("read site: %w", err)
		}
		if exists {
			return "", ErrOwnSite
		}
		return "", visits.ErrUnknownSite
	}
	if err != nil {
		return "", fmt.Errorf("replace code: %w", err)
	}
	return origin, nil
}

// codeIsValid ends a code after exactly 7 days. A day can have 23 hours where clocks change, so it counts hours.
const codeIsValid = `verify_code_created_at > now() - interval '168 hours'`

// Ownership is what is known about a site before its owner is checked.
type Ownership struct {
	Origin   string
	State    string
	Own      bool   // the operator's own site
	CodeHash []byte // nil when there is no code that can still be used
}

// SiteOwnership reads a site in any state.
func (s *Store) SiteOwnership(ctx context.Context, siteID string) (Ownership, error) {
	var site Ownership
	err := s.pool.QueryRow(ctx, `
		SELECT origin, state, own_site, CASE WHEN `+codeIsValid+` THEN verify_code_hash END
		FROM sites WHERE site_id = $1`, siteID).Scan(&site.Origin, &site.State, &site.Own, &site.CodeHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ownership{}, visits.ErrUnknownSite
	}
	if err != nil {
		return Ownership{}, fmt.Errorf("read site: %w", err)
	}
	return site, nil
}

// ActivateSite lets a pending site count. It checks the code once more, because it can run out or be replaced
// while the site is asked for it.
func (s *Store) ActivateSite(ctx context.Context, siteID string, codeHash []byte) error {
	changed, err := s.pool.Exec(ctx, `
		UPDATE sites SET state = 'active'
		WHERE site_id = $1 AND state = 'pending' AND verify_code_hash = $2 AND `+codeIsValid, siteID, codeHash)
	if err != nil {
		return fmt.Errorf("activate site: %w", err)
	}
	if changed.RowsAffected() == 0 {
		return ErrCodeNotValid
	}
	return nil
}

// IssueKey saves a new key's hash and uses up the code. An own site needs no code. With replace, the site's
// current key stops working at the same moment.
func (s *Store) IssueKey(ctx context.Context, siteID string, codeHash, keyHash []byte, replace bool) error {
	saved := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The next statement locks the site. If this computer then lost its network, the site could not count.
		if _, err := tx.Exec(ctx, `SET LOCAL idle_in_transaction_session_timeout = '5s'`); err != nil {
			return fmt.Errorf("limit transaction: %w", err)
		}
		used, err := tx.Exec(ctx, `
			UPDATE sites SET verify_code_hash = NULL, verify_code_created_at = NULL
			WHERE site_id = $1 AND state <> 'pending' AND (own_site OR (verify_code_hash = $2 AND `+codeIsValid+`))`, siteID, codeHash)
		if err != nil {
			return fmt.Errorf("use code: %w", err)
		}
		if used.RowsAffected() == 0 {
			return ErrCodeNotValid
		}
		if replace {
			if _, err := tx.Exec(ctx, cancelKey, siteID); err != nil {
				return fmt.Errorf("cancel old key: %w", err)
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO site_keys (key_hash, site_id) VALUES ($1, $2)`, keyHash, siteID)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" { // unique_violation
			return ErrKeyExists
		}
		if err != nil {
			return fmt.Errorf("save key: %w", err)
		}
		saved = true
		return nil
	})
	if err != nil && saved {
		return fmt.Errorf("%w: %w", ErrKeyLost, err)
	}
	return err
}

const cancelKey = `UPDATE site_keys SET cancelled_at = now() WHERE site_id = $1 AND cancelled_at IS NULL`

// CancelKey makes a site's key useless.
func (s *Store) CancelKey(ctx context.Context, siteID string) error {
	changed, err := s.pool.Exec(ctx, cancelKey, siteID)
	if err != nil {
		return fmt.Errorf("cancel key: %w", err)
	}
	if changed.RowsAffected() == 0 {
		return ErrNoKey
	}
	return nil
}
