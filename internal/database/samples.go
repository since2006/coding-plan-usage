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
			(sampled_at, account_id, level, percent, reset_at) VALUES (?, ?, ?, ?, ?)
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
				if _, err := statement.ExecContext(ctx, sampledAt.Unix(), usage.ID, period.Level, period.Percent, resetAt); err != nil {
					return fmt.Errorf("写入用量记录: %w", err)
				}
			}
		}
		return nil
	})
}

// UsageHistory returns the samples of one quota window since a point in time.
// Accounts without samples are left out.
func (database *DB) UsageHistory(ctx context.Context, level string, since time.Time) ([]model.UsageSeries, error) {
	rows, err := database.sql.QueryContext(ctx, `SELECT id, name, provider, sampled_at, percent, ifnull(reset_at, 0)
		FROM accounts CROSS JOIN usage_samples ON account_id = id AND level = ? AND sampled_at >= ?
		ORDER BY accounts.rowid, sampled_at`, level, since.Unix())
	if err != nil {
		return nil, fmt.Errorf("读取历史用量: %w", err)
	}
	defer rows.Close()
	var history []model.UsageSeries
	current := ""
	for rows.Next() {
		var id, name, provider string
		var sampledAt, resetAt int64
		var sample model.UsageSample
		if err := rows.Scan(&id, &name, &provider, &sampledAt, &sample.Percent, &resetAt); err != nil {
			return nil, fmt.Errorf("读取历史用量: %w", err)
		}
		sample.At = time.Unix(sampledAt, 0)
		if resetAt > 0 {
			sample.ResetAt = time.Unix(resetAt, 0)
		}
		if id != current {
			current = id
			history = append(history, model.UsageSeries{Account: name, Provider: provider})
		}
		series := &history[len(history)-1]
		series.Samples = append(series.Samples, sample)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取历史用量: %w", err)
	}
	return history, nil
}
