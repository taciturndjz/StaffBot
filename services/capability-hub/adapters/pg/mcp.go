package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"staffbot/kit/idgen"
	"staffbot/services/capability-hub/domain"
	"staffbot/services/capability-hub/ports"
)

// ListMCPServers 按 names 白名单过滤（空 = 全部）；**不返回凭据**（列里根本不 select）。
func (s *Store) ListMCPServers(ctx context.Context, tenantID string, names []string) ([]ports.MCPServer, error) {
	rows, err := s.Pool.Query(ctx, `
SELECT id, tenant_id, name, endpoint_url, auth_mode, enabled, timeout_ms, created_by
FROM cap.mcp_server
WHERE tenant_id=$1 AND (COALESCE(cardinality($2::text[]), 0) = 0 OR name = ANY($2::text[]))
ORDER BY name`, tenantID, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.MCPServer
	for rows.Next() {
		var m ports.MCPServer
		if err := rows.Scan(&m.ID, &m.TenantID, &m.Name, &m.EndpointURL, &m.AuthMode,
			&m.Enabled, &m.TimeoutMS, &m.CreatedBy); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetMCPServer 带 credententials_enc（装配时要解密调用，业务层只用不读）。
func (s *Store) GetMCPServer(ctx context.Context, tenantID, name string) (*ports.MCPServer, error) {
	var m ports.MCPServer
	err := s.Pool.QueryRow(ctx, `
SELECT id, tenant_id, name, endpoint_url, auth_mode, credentials_enc, enabled, timeout_ms, created_by
FROM cap.mcp_server WHERE tenant_id=$1 AND name=$2`, tenantID, name).
		Scan(&m.ID, &m.TenantID, &m.Name, &m.EndpointURL, &m.AuthMode, &m.CredentialsEnc,
			&m.Enabled, &m.TimeoutMS, &m.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// UpsertMCPServer：凭据只在非空时覆盖（编辑时不填 = 保留原凭据，避免被迫重填明文）。
func (s *Store) UpsertMCPServer(ctx context.Context, m *ports.MCPServer) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO cap.mcp_server (id, tenant_id, name, endpoint_url, auth_mode, credentials_enc,
                            enabled, timeout_ms, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT (tenant_id, name) DO UPDATE
SET endpoint_url = EXCLUDED.endpoint_url,
    auth_mode = EXCLUDED.auth_mode,
    credentials_enc = COALESCE(EXCLUDED.credentials_enc, cap.mcp_server.credentials_enc),
    enabled = EXCLUDED.enabled,
    timeout_ms = EXCLUDED.timeout_ms,
    updated_at = now()`,
		pick(m.ID, idgen.New()), m.TenantID, m.Name, m.EndpointURL, m.AuthMode, m.CredentialsEnc,
		m.Enabled, m.TimeoutMS, m.CreatedBy)
	return err
}

func (s *Store) DeleteMCPServer(ctx context.Context, tenantID, name string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM cap.mcp_server WHERE tenant_id=$1 AND name=$2`, tenantID, name)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func pick(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ ports.MCPServerStore = (*Store)(nil)
