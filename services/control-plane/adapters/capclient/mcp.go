package capclient

import (
	"context"

	capabilityv1 "staffbot/contracts/gen/go/staffbot/capability/v1"
	"staffbot/services/control-plane/app"
)

// ListMCPServers 列出 MCP Server（**不含凭据**，只有 has_credentials）。
func (a *Adapter) ListMCPServers(ctx context.Context, tenantID string, names []string) ([]app.MCPServerView, error) {
	resp, err := a.C.ListMCPServersRPC(ctx, &capabilityv1.ListMCPServersRequest{TenantId: tenantID, Names: names})
	if err != nil {
		return nil, err
	}
	out := make([]app.MCPServerView, 0, len(resp.GetServers()))
	for _, s := range resp.GetServers() {
		out = append(out, app.MCPServerView{
			Name: s.GetName(), EndpointURL: s.GetEndpointUrl(), AuthMode: s.GetAuthMode(),
			HasCredentials: s.GetHasCredentials(),
			Enabled:        s.GetEnabled(), ToolCount: int(s.GetToolCount()), UpdatedAt: s.GetUpdatedAt(),
		})
	}
	return out, nil
}

func (a *Adapter) UpsertMCPServer(ctx context.Context, tenantID string, in app.MCPServerInput) error {
	_, err := a.C.UpsertMCPServerRPC(ctx, &capabilityv1.UpsertMCPServerRequest{
		TenantId: tenantID, Name: in.Name, EndpointUrl: in.EndpointURL, AuthMode: in.AuthMode,
		Credentials: in.Credentials, Enabled: in.Enabled, TimeoutMs: int32(in.TimeoutMS), ActorId: in.ActorID,
	})
	return err
}

func (a *Adapter) DeleteMCPServer(ctx context.Context, tenantID, name, actorID string) (bool, error) {
	resp, err := a.C.DeleteMCPServerRPC(ctx, &capabilityv1.DeleteMCPServerRequest{
		TenantId: tenantID, Name: name, ActorId: actorID,
	})
	if err != nil {
		return false, err
	}
	return resp.GetDeleted(), nil
}

func (a *Adapter) TestMCPServer(ctx context.Context, tenantID, name string) (bool, string, []string, string, error) {
	resp, err := a.C.TestMCPServerRPC(ctx, &capabilityv1.TestMCPServerRequest{
		TenantId: tenantID, Name: name,
	})
	if err != nil {
		return false, "", nil, "fatal", err
	}
	return resp.GetOk(), resp.GetMessage(), resp.GetToolNames(), resp.GetErrorKind(), nil
}

var _ app.MCPDirectory = (*Adapter)(nil)
