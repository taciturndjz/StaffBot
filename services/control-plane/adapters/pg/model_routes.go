package pg

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"staffbot/services/control-plane/domain"
)

type routeConfigBlob struct {
	DisplayName   string `json:"display_name,omitempty"`
	Description   string `json:"description,omitempty"`
	ProviderID    string `json:"provider_id,omitempty"`
	Provider      string `json:"provider,omitempty"`
	ModelName     string `json:"model_name,omitempty"`
	BaseURL       string `json:"base_url,omitempty"`
	FallbackModel string `json:"fallback_model,omitempty"`
	IsDefault     bool   `json:"is_default,omitempty"`
	DryRun        *bool  `json:"dry_run,omitempty"`
	Status        string `json:"status,omitempty"`
	Primary       *struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	} `json:"primary,omitempty"`
}

const modelRouteSQL = `
SELECT r.id::text, r.tenant_id::text, COALESCE(r.owner_id::text,''), COALESCE(om.display_name,''),
       r.name, COALESCE(r.config::text,'{}'),
       COALESCE(p.id::text,''), COALESCE(p.provider,''), COALESCE(p.base_url,''),
       COALESCE(p.credentials_enc, ''::bytea), r.updated_at
FROM cp.model_route r
LEFT JOIN cp.member om ON om.id = r.owner_id
LEFT JOIN cp.model_provider p
  ON p.tenant_id = r.tenant_id
 AND p.id = NULLIF(r.config->>'provider_id','')::uuid`

func scanModelRoute(row pgx.Row) (*domain.ModelRoute, error) {
	var r domain.ModelRoute
	var cfgText, provID, provName, provBase string
	var keyEnc []byte
	var updated time.Time
	if err := row.Scan(&r.ID, &r.TenantID, &r.OwnerID, &r.OwnerName, &r.Name, &cfgText,
		&provID, &provName, &provBase, &keyEnc, &updated); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	var blob routeConfigBlob
	_ = json.Unmarshal([]byte(cfgText), &blob)
	r.DisplayName = blob.DisplayName
	r.Description = blob.Description
	r.ProviderID = blob.ProviderID
	if r.ProviderID == "" {
		r.ProviderID = provID
	}
	r.Provider = blob.Provider
	if r.Provider == "" && blob.Primary != nil {
		r.Provider = blob.Primary.Provider
	}
	if r.Provider == "" {
		r.Provider = provName
	}
	r.ModelName = blob.ModelName
	if r.ModelName == "" && blob.Primary != nil {
		r.ModelName = blob.Primary.Model
	}
	r.BaseURL = blob.BaseURL
	if r.BaseURL == "" {
		r.BaseURL = provBase
	}
	r.FallbackModel = blob.FallbackModel
	r.IsDefault = blob.IsDefault || r.Name == "default-chat"
	r.Status = blob.Status
	if r.Status == "" {
		r.Status = "active"
	}
	r.APIKeyEnc = keyEnc
	r.HasAPIKey = len(keyEnc) > 0
	if blob.DryRun != nil {
		r.DryRun = *blob.DryRun
	} else {
		r.DryRun = r.Provider == "stub" || !r.HasAPIKey
	}
	if r.DisplayName == "" && r.Name == "default-chat" {
		r.DisplayName = "默认对话模型"
	}
	r.UpdatedAt = ts(updated)
	return &r, nil
}

func (s *Store) ListModelRoutes(ctx context.Context, tenantID string) ([]domain.ModelRoute, error) {
	rows, err := s.Pool.Query(ctx, modelRouteSQL+` WHERE r.tenant_id=$1 ORDER BY (r.name='default-chat') DESC, r.updated_at DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ModelRoute
	for rows.Next() {
		r, err := scanModelRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *Store) GetModelRoute(ctx context.Context, tenantID, id string) (*domain.ModelRoute, error) {
	return scanModelRoute(s.Pool.QueryRow(ctx, modelRouteSQL+` WHERE r.tenant_id=$1 AND r.id=$2`, tenantID, id))
}

func (s *Store) GetModelRouteByName(ctx context.Context, tenantID, name string) (*domain.ModelRoute, error) {
	return scanModelRoute(s.Pool.QueryRow(ctx, modelRouteSQL+` WHERE r.tenant_id=$1 AND r.name=$2`, tenantID, name))
}

func (s *Store) UpsertModelRoute(ctx context.Context, r *domain.ModelRoute) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	enc := r.APIKeyEnc
	if enc == nil {
		enc = []byte{}
	}
	if r.ProviderID != "" {
		if _, err := tx.Exec(ctx, `
INSERT INTO cp.model_provider (id, tenant_id, provider, credentials_enc, base_url, status)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE
SET provider=EXCLUDED.provider, credentials_enc=EXCLUDED.credentials_enc,
    base_url=EXCLUDED.base_url, status=EXCLUDED.status, updated_at=now()`,
			r.ProviderID, r.TenantID, r.Provider, enc, r.BaseURL, r.Status); err != nil {
			return err
		}
	}
	dry := r.DryRun
	blob := routeConfigBlob{
		DisplayName: r.DisplayName, Description: r.Description, ProviderID: r.ProviderID,
		Provider: r.Provider, ModelName: r.ModelName, BaseURL: r.BaseURL,
		FallbackModel: r.FallbackModel, IsDefault: r.IsDefault, DryRun: &dry, Status: r.Status,
	}
	blob.Primary = &struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}{Provider: r.Provider, Model: r.ModelName}
	raw, _ := json.Marshal(blob)
	if _, err := tx.Exec(ctx, `
INSERT INTO cp.model_route (id, tenant_id, name, strategy, config, owner_id)
VALUES ($1, $2, $3, 'primary_fallback', $4::jsonb, NULLIF($5,'')::uuid)
ON CONFLICT (id) DO UPDATE
SET name=EXCLUDED.name, config=EXCLUDED.config, owner_id=EXCLUDED.owner_id, updated_at=now()`,
		r.ID, r.TenantID, strings.TrimSpace(r.Name), string(raw), r.OwnerID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteModelRoute(ctx context.Context, tenantID, id string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var provID string
	_ = tx.QueryRow(ctx, `SELECT COALESCE(config->>'provider_id','') FROM cp.model_route WHERE tenant_id=$1 AND id=$2`, tenantID, id).Scan(&provID)
	tag, err := tx.Exec(ctx, `DELETE FROM cp.model_route WHERE tenant_id=$1 AND id=$2`, tenantID, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	if provID != "" {
		_, _ = tx.Exec(ctx, `DELETE FROM cp.model_provider WHERE tenant_id=$1 AND id=$2`, tenantID, provID)
	}
	return tx.Commit(ctx)
}

func (s *Store) GetAgentUserMode(ctx context.Context, tenantID, employeeID, memberID string) (string, error) {
	var mode string
	err := s.Pool.QueryRow(ctx, `SELECT mode FROM cp.agent_user_mode
WHERE tenant_id=$1 AND employee_id=$2 AND member_id=$3`, tenantID, employeeID, memberID).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return mode, err
}

func (s *Store) SetAgentUserMode(ctx context.Context, tenantID, employeeID, memberID, mode string) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO cp.agent_user_mode (tenant_id,employee_id,member_id,mode)
VALUES ($1,$2,$3,$4)
ON CONFLICT (tenant_id,employee_id,member_id) DO UPDATE SET mode=EXCLUDED.mode, updated_at=now()`,
		tenantID, employeeID, memberID, mode)
	return err
}

func (s *Store) DeleteAgentUserMode(ctx context.Context, tenantID, employeeID, memberID string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM cp.agent_user_mode
WHERE tenant_id=$1 AND employee_id=$2 AND member_id=$3`, tenantID, employeeID, memberID)
	return err
}
