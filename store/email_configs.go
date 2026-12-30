package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// BrandNameKey is the JSON key inside encrypted credentials holding an org's
// product display name for platform emails.
const BrandNameKey = "brandName"

// EmailProviderConfig mirrors notifications.email_provider_configs.
type EmailProviderConfig struct {
	ID                   string
	OrganizationID       string
	Provider             string
	CredentialsEncrypted string
	Active               bool
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// EmailProviderConfigResponse is the masked wire view returned by the admin API.
type EmailProviderConfigResponse struct {
	ID             string    `json:"id"`
	OrganizationID string    `json:"organizationId"`
	Provider       string    `json:"provider"`
	KeyHint        string    `json:"keyHint"`
	FromEmail      string    `json:"fromEmail"`
	FromName       string    `json:"fromName"`
	BrandName      string    `json:"brandName"`
	Active         bool      `json:"active"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// ListEmailConfigs returns every org's config with apiKey masked to keyHint.
func (s *Store) ListEmailConfigs(ctx context.Context) ([]EmailProviderConfigResponse, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, organization_id, provider, credentials_encrypted, active, created_at, updated_at
		FROM notifications.email_provider_configs
		ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("list email configs: %w", err)
	}
	defer rows.Close()

	out := []EmailProviderConfigResponse{}
	for rows.Next() {
		var cfg EmailProviderConfig
		if err := rows.Scan(&cfg.ID, &cfg.OrganizationID, &cfg.Provider, &cfg.CredentialsEncrypted, &cfg.Active, &cfg.CreatedAt, &cfg.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan email config: %w", err)
		}
		out = append(out, s.maskConfig(cfg))
	}
	return out, rows.Err()
}

// GetEmailConfigByID returns the raw config row by primary key.
func (s *Store) GetEmailConfigByID(ctx context.Context, id string) (EmailProviderConfig, error) {
	var cfg EmailProviderConfig
	err := s.db.QueryRowContext(ctx, `
		SELECT id, organization_id, provider, credentials_encrypted, active, created_at, updated_at
		FROM notifications.email_provider_configs
		WHERE id = $1`, id).
		Scan(&cfg.ID, &cfg.OrganizationID, &cfg.Provider, &cfg.CredentialsEncrypted, &cfg.Active, &cfg.CreatedAt, &cfg.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return EmailProviderConfig{}, ErrNotFound
	}
	if err != nil {
		return EmailProviderConfig{}, fmt.Errorf("get email config by id: %w", err)
	}
	return cfg, nil
}

// GetEmailConfigByOrg returns the raw config row (with encrypted credentials) for orgID.
func (s *Store) GetEmailConfigByOrg(ctx context.Context, orgID string) (EmailProviderConfig, error) {
	var cfg EmailProviderConfig
	err := s.db.QueryRowContext(ctx, `
		SELECT id, organization_id, provider, credentials_encrypted, active, created_at, updated_at
		FROM notifications.email_provider_configs
		WHERE organization_id = $1`, orgID).
		Scan(&cfg.ID, &cfg.OrganizationID, &cfg.Provider, &cfg.CredentialsEncrypted, &cfg.Active, &cfg.CreatedAt, &cfg.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return EmailProviderConfig{}, ErrNotFound
	}
	if err != nil {
		return EmailProviderConfig{}, fmt.Errorf("get email config: %w", err)
	}
	return cfg, nil
}

// DecryptCredentials decrypts and parses credentials_encrypted into a string map.
func (s *Store) DecryptCredentials(encrypted string) (map[string]string, error) {
	plain, err := s.cipher.Decrypt(encrypted)
	if err != nil {
		return nil, err
	}
	var creds map[string]string
	if err := json.Unmarshal([]byte(plain), &creds); err != nil {
		return nil, fmt.Errorf("unmarshal credentials: %w", err)
	}
	if creds == nil {
		creds = map[string]string{}
	}
	return creds, nil
}

// BrandName returns the org's custom email brand name, or "" when unset.
func (s *Store) BrandName(ctx context.Context, orgID string) string {
	if orgID == "" {
		return ""
	}
	cfg, err := s.GetEmailConfigByOrg(ctx, orgID)
	if err != nil {
		return ""
	}
	creds, err := s.DecryptCredentials(cfg.CredentialsEncrypted)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(creds[BrandNameKey])
}

// UpsertEmailConfig creates or updates an org's email config transactionally
// (FOR UPDATE lock on existing row so concurrent key rotations cannot clobber
// each other), matching Java's exact merge semantics:
//   - Blank or omitted apiKey keeps the stored apiKey.
//   - Omitted brandName key keeps the stored brandName; explicit "" clears it.
//   - Upsert always sets active = true.
func (s *Store) UpsertEmailConfig(ctx context.Context, orgID, provider string, incoming map[string]string) (EmailProviderConfigResponse, error) {
	var saved EmailProviderConfig
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		merged := make(map[string]string, len(incoming))
		for k, v := range incoming {
			merged[k] = v
		}

		var existingEnc string
		err := tx.QueryRowContext(ctx, `
			SELECT credentials_encrypted
			FROM notifications.email_provider_configs
			WHERE organization_id = $1
			FOR UPDATE`, orgID).Scan(&existingEnc)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("lock email config: %w", err)
		}
		if err == nil {
			if stored, derr := s.DecryptCredentials(existingEnc); derr == nil {
				if strings.TrimSpace(merged["apiKey"]) == "" && stored["apiKey"] != "" {
					merged["apiKey"] = stored["apiKey"]
				}
				if _, hasBrand := merged[BrandNameKey]; !hasBrand {
					if prev, ok := stored[BrandNameKey]; ok {
						merged[BrandNameKey] = prev
					}
				}
			} else {
				slog.Warn("email config decrypt failed during upsert merge", "org_id", orgID, "err", derr)
			}
		}

		raw, err := json.Marshal(merged)
		if err != nil {
			return fmt.Errorf("marshal credentials: %w", err)
		}
		enc, err := s.cipher.Encrypt(string(raw))
		if err != nil {
			return err
		}

		return tx.QueryRowContext(ctx, `
			INSERT INTO notifications.email_provider_configs (organization_id, provider, credentials_encrypted, active)
			VALUES ($1, $2, $3, true)
			ON CONFLICT (organization_id) DO UPDATE SET
				provider = EXCLUDED.provider,
				credentials_encrypted = EXCLUDED.credentials_encrypted,
				active = true,
				updated_at = now()
			RETURNING id, organization_id, provider, credentials_encrypted, active, created_at, updated_at`,
			orgID, provider, enc).
			Scan(&saved.ID, &saved.OrganizationID, &saved.Provider, &saved.CredentialsEncrypted, &saved.Active, &saved.CreatedAt, &saved.UpdatedAt)
	})
	if err != nil {
		return EmailProviderConfigResponse{}, fmt.Errorf("upsert email config: %w", err)
	}
	return s.maskConfig(saved), nil
}

// DeleteEmailConfig deletes a provider config row by primary key, returning
// ErrNotFound when no row has that id.
func (s *Store) DeleteEmailConfig(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notifications.email_provider_configs WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete email config: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete email config: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) maskConfig(cfg EmailProviderConfig) EmailProviderConfigResponse {
	creds, err := s.DecryptCredentials(cfg.CredentialsEncrypted)
	if err != nil {
		slog.Warn("email config decrypt failed while masking", "org_id", cfg.OrganizationID, "id", cfg.ID, "err", err)
		creds = map[string]string{}
	}
	apiKey := creds["apiKey"]
	hint := "****"
	if len(apiKey) >= 4 {
		hint = "..." + apiKey[len(apiKey)-4:]
	}
	return EmailProviderConfigResponse{
		ID:             cfg.ID,
		OrganizationID: cfg.OrganizationID,
		Provider:       cfg.Provider,
		KeyHint:        hint,
		FromEmail:      creds["fromEmail"],
		FromName:       creds["fromName"],
		BrandName:      creds[BrandNameKey],
		Active:         cfg.Active,
		CreatedAt:      cfg.CreatedAt.UTC(),
		UpdatedAt:      cfg.UpdatedAt.UTC(),
	}
}
