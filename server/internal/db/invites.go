package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	ErrInviteUsed    = errors.New("invite already used")
	ErrInviteExpired = errors.New("invite expired")
	ErrSelfPairing   = errors.New("cannot pair with yourself")
	ErrAlreadyPaired = errors.New("already paired")
)

func (d *DB) CreateInvite(ctx context.Context, code string, inviterUserID int64, ttl time.Duration) (*Invite, error) {
	now := time.Now().Unix()
	expiresAt := time.Now().Add(ttl).Unix()
	_, err := d.ExecContext(ctx,
		`INSERT INTO pairing_invites (code, inviter_user_id, expires_at, used, created_at) VALUES (?, ?, ?, 0, ?)`,
		code, inviterUserID, expiresAt, now,
	)
	if err != nil {
		return nil, err
	}
	return &Invite{Code: code, InviterUserID: inviterUserID, ExpiresAt: expiresAt, CreatedAt: now}, nil
}

func (d *DB) GetInvite(ctx context.Context, code string) (*Invite, error) {
	row := d.QueryRowContext(ctx,
		`SELECT code, inviter_user_id, expires_at, used, created_at FROM pairing_invites WHERE code = ?`,
		code,
	)
	var inv Invite
	var used int
	if err := row.Scan(&inv.Code, &inv.InviterUserID, &inv.ExpiresAt, &used, &inv.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	inv.Used = used != 0
	return &inv, nil
}

func (d *DB) MarkInviteUsed(ctx context.Context, code string) error {
	_, err := d.ExecContext(ctx, `UPDATE pairing_invites SET used = 1 WHERE code = ?`, code)
	return err
}

// AcceptInvite atomically validates and consumes a single-use invite code,
// creating the pairing in canonical user-ID order and returning it alongside
// the inviter's display name. Running the entire check-and-write sequence in
// one transaction prevents concurrent acceptances from creating multiple
// pairings from one code, returning duplicate-key errors on double-taps, or
// leaving a pairing created with the invite still marked unused.
func (d *DB) AcceptInvite(ctx context.Context, code string, accepterUserID int64, now time.Time) (*Pairing, string, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()

	var inv Invite
	var used int
	err = tx.QueryRowContext(ctx,
		`SELECT code, inviter_user_id, expires_at, used, created_at FROM pairing_invites WHERE code = ?`,
		code,
	).Scan(&inv.Code, &inv.InviterUserID, &inv.ExpiresAt, &used, &inv.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}
	if used != 0 {
		return nil, "", ErrInviteUsed
	}
	if inv.ExpiresAt < now.Unix() {
		return nil, "", ErrInviteExpired
	}
	if inv.InviterUserID == accepterUserID {
		return nil, "", ErrSelfPairing
	}

	a, b := inv.InviterUserID, accepterUserID
	if a > b {
		a, b = b, a
	}
	var existingID int64
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM pairings WHERE user_a_id = ? AND user_b_id = ?`,
		a, b,
	).Scan(&existingID)
	if err == nil {
		return nil, "", ErrAlreadyPaired
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, "", err
	}

	markRes, err := tx.ExecContext(ctx,
		`UPDATE pairing_invites SET used = 1 WHERE code = ? AND used = 0`,
		inv.Code,
	)
	if err != nil {
		return nil, "", err
	}
	affected, err := markRes.RowsAffected()
	if err != nil {
		return nil, "", err
	}
	if affected == 0 {
		return nil, "", ErrInviteUsed
	}

	ts := now.Unix()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO pairings (user_a_id, user_b_id, a_can_wake_b, b_can_wake_a, created_at) VALUES (?, ?, 1, 1, ?)`,
		a, b, ts,
	)
	if err != nil {
		return nil, "", err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, "", err
	}

	var inviterName string
	if err := tx.QueryRowContext(ctx,
		`SELECT display_name FROM users WHERE id = ?`,
		inv.InviterUserID,
	).Scan(&inviterName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}

	if err := tx.Commit(); err != nil {
		return nil, "", err
	}

	return &Pairing{
		ID:            id,
		UserAID:       a,
		UserBID:       b,
		ACanWakeB:     true,
		BCanWakeA:     true,
		CreatedAt:     ts,
		AAcceptsFromB: true,
		BAcceptsFromA: true,
	}, inviterName, nil
}

// DeleteExpiredInvites purges invites past their expiry (used or not) --
// they can never be accepted again, so keeping them only grows the table.
func (d *DB) DeleteExpiredInvites(ctx context.Context, now time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM pairing_invites WHERE expires_at < ?`, now.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
