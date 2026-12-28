package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// CreateTrigger records a wake about to be sent; sound and image are the
// requested keys, or "" for none (the receiver's own default sound).
func (d *DB) CreateTrigger(ctx context.Context, pairingID, fromUserID, toUserID int64, sound, image string) (*Trigger, error) {
	now := time.Now().Unix()
	res, err := d.ExecContext(ctx,
		`INSERT INTO triggers (pairing_id, from_user_id, to_user_id, created_at, send_status, sound, image) VALUES (?, ?, ?, ?, 'pending', NULLIF(?, ''), NULLIF(?, ''))`,
		pairingID, fromUserID, toUserID, now, sound, image,
	)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &Trigger{ID: id, PairingID: pairingID, FromUserID: fromUserID, ToUserID: toUserID, CreatedAt: now, SendStatus: "pending"}, nil
}

func (d *DB) UpdateTriggerSendResult(ctx context.Context, triggerID int64, status, messageID, sendErr string) error {
	_, err := d.ExecContext(ctx,
		`UPDATE triggers SET send_status = ?, fcm_message_id = NULLIF(?, ''), send_error = NULLIF(?, '') WHERE id = ?`,
		status, messageID, sendErr, triggerID,
	)
	return err
}

func (d *DB) AckTrigger(ctx context.Context, triggerID, ackingUserID int64) error {
	res, err := d.ExecContext(ctx,
		`UPDATE triggers SET ack_received_at = ? WHERE id = ? AND to_user_id = ? AND ack_received_at IS NULL`,
		time.Now().Unix(), triggerID, ackingUserID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DismissTrigger records that the person woken (dismissingUserID, who must
// be the trigger's recipient) stopped the alarm themselves. Only the first
// dismissal counts; repeating it is a no-op success. A dismissal also
// implies the alarm rang, so it fills in a missing ack (e.g. one still
// queued on a phone that rang before its first unlock).
func (d *DB) DismissTrigger(ctx context.Context, triggerID, dismissingUserID int64) error {
	now := time.Now().Unix()
	res, err := d.ExecContext(ctx,
		`UPDATE triggers SET dismissed_at = ?, ack_received_at = COALESCE(ack_received_at, ?)
		 WHERE id = ? AND to_user_id = ? AND dismissed_at IS NULL`,
		now, now, triggerID, dismissingUserID,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		return nil
	}
	t, err := d.GetTrigger(ctx, triggerID)
	if err != nil || t.ToUserID != dismissingUserID {
		return ErrNotFound
	}
	return nil // already dismissed
}

// DeleteTriggersBefore removes wake history older than cutoff (privacy: the
// history is only useful for recent days). Returns how many were removed.
func (d *DB) DeleteTriggersBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM triggers WHERE created_at < ?`, cutoff.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (d *DB) GetTrigger(ctx context.Context, id int64) (*Trigger, error) {
	row := d.QueryRowContext(ctx,
		`SELECT id, pairing_id, from_user_id, to_user_id, created_at, fcm_message_id, send_status, send_error, ack_received_at, dismissed_at FROM triggers WHERE id = ?`,
		id,
	)
	var t Trigger
	if err := row.Scan(&t.ID, &t.PairingID, &t.FromUserID, &t.ToUserID, &t.CreatedAt, &t.FCMMessageID, &t.SendStatus, &t.SendError, &t.AckReceivedAt, &t.DismissedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &t, nil
}

func (d *DB) ListTriggersForPairing(ctx context.Context, pairingID int64, limit int) ([]Trigger, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, pairing_id, from_user_id, to_user_id, created_at, fcm_message_id, send_status, send_error, ack_received_at, dismissed_at
		 FROM triggers WHERE pairing_id = ? ORDER BY created_at DESC LIMIT ?`,
		pairingID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Trigger
	for rows.Next() {
		var t Trigger
		if err := rows.Scan(&t.ID, &t.PairingID, &t.FromUserID, &t.ToUserID, &t.CreatedAt, &t.FCMMessageID, &t.SendStatus, &t.SendError, &t.AckReceivedAt, &t.DismissedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TriggerNotSent is the send_status of a wake FCM refused: nothing was
// delivered, so it doesn't count against the cooldown or the daily cap --
// unless the phone acked it after all, which proves otherwise.
const TriggerNotSent = "not_sent"

// CountTriggersSince counts triggers sent *from* fromUserID within this
// pairing since the given unix timestamp, leaving out the ones known not to
// have been sent -- used for the daily rate-limit cap.
func (d *DB) CountTriggersSince(ctx context.Context, pairingID, fromUserID int64, since int64) (int, error) {
	var count int
	err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM triggers WHERE pairing_id = ? AND from_user_id = ? AND created_at >= ? AND (send_status != ? OR ack_received_at IS NOT NULL)`,
		pairingID, fromUserID, since, TriggerNotSent,
	).Scan(&count)
	return count, err
}

// CountUnsentTriggersSince is the other half: the attempts since then that
// are known not to have been sent.
func (d *DB) CountUnsentTriggersSince(ctx context.Context, pairingID, fromUserID int64, since int64) (int, error) {
	var count int
	err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM triggers WHERE pairing_id = ? AND from_user_id = ? AND created_at >= ? AND send_status = ? AND ack_received_at IS NULL`,
		pairingID, fromUserID, since, TriggerNotSent,
	).Scan(&count)
	return count, err
}

// LastTriggerAt returns the unix timestamp of the most recent trigger from
// fromUserID within this pairing that was or may have been sent, or 0 if
// none exists -- used for the cooldown check.
func (d *DB) LastTriggerAt(ctx context.Context, pairingID, fromUserID int64) (int64, error) {
	var ts sql.NullInt64
	err := d.QueryRowContext(ctx,
		`SELECT MAX(created_at) FROM triggers WHERE pairing_id = ? AND from_user_id = ? AND (send_status != ? OR ack_received_at IS NOT NULL)`,
		pairingID, fromUserID, TriggerNotSent,
	).Scan(&ts)
	if err != nil {
		return 0, err
	}
	if !ts.Valid {
		return 0, nil
	}
	return ts.Int64, nil
}
