package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"coding-plan-usage/internal/model"
)

// RecordUsage stores one row per reported period. Accounts whose query failed
// leave a gap instead of a misleading zero.
func (database *DB) RecordUsage(ctx context.Context, sampledAt time.Time, usages []model.AccountUsage) error {
	return database.transact(ctx, func(transaction *sql.Tx) error {
		statement, err := transaction.PrepareContext(ctx, `INSERT INTO usage_samples
			(sampled_at, provider, account, level, percent, reset_at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT DO NOTHING`)
		if err != nil {
			return fmt.Errorf("准备写入用量记录: %w", err)
		}
		defer statement.Close()
		for _, usage := range usages {
			if usage.Error != "" {
				continue
			}
			for _, period := range usage.Periods {
				var resetAt sql.NullInt64
				if period.ResetAt != nil {
					resetAt = sql.NullInt64{Int64: period.ResetAt.Unix(), Valid: true}
				}
				if _, err := statement.ExecContext(ctx, sampledAt.Unix(), usage.Provider, usage.Account, period.Level, period.Percent, resetAt); err != nil {
					return fmt.Errorf("写入用量记录: %w", err)
				}
			}
		}
		return nil
	})
}
