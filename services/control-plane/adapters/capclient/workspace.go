package capclient

import (
	"context"

	capabilityv1 "staffbot/contracts/gen/go/staffbot/capability/v1"
	"staffbot/services/control-plane/app"
)

// WorkspaceFiles 把 gRPC WorkspaceService 适配成 app.WorkspaceFiles 端口。
func (a *Adapter) SyncInputs(ctx context.Context, tenantID, workspaceID string, files []app.WorkspaceFileRef) ([]string, []string, error) {
	in := make([]*capabilityv1.WorkspaceFile, 0, len(files))
	for _, f := range files {
		in = append(in, &capabilityv1.WorkspaceFile{
			ObjectKey: f.ObjectKey, Filename: f.Filename, ContentType: f.ContentType,
			SizeBytes: f.SizeBytes, Sha256: f.SHA256,
		})
	}
	resp, err := a.C.workspace.SyncInputs(ctx, &capabilityv1.SyncInputsRequest{
		TenantId: tenantID, WorkspaceId: workspaceID, Files: in,
	})
	if err != nil {
		return nil, nil, err
	}
	return resp.GetPaths(), resp.GetSkipped(), nil
}

func (a *Adapter) CollectOutputs(ctx context.Context, tenantID, workspaceID, runID string) ([]app.WorkspaceFileRef, []string, error) {
	resp, err := a.C.workspace.CollectOutputs(ctx, &capabilityv1.CollectOutputsRequest{
		TenantId: tenantID, WorkspaceId: workspaceID, RunId: runID,
	})
	if err != nil {
		return nil, nil, err
	}
	out := make([]app.WorkspaceFileRef, 0, len(resp.GetFiles()))
	for _, f := range resp.GetFiles() {
		out = append(out, app.WorkspaceFileRef{
			ObjectKey: f.GetObjectKey(), Filename: f.GetFilename(),
			ContentType: f.GetContentType(), SizeBytes: f.GetSizeBytes(), SHA256: f.GetSha256(),
		})
	}
	return out, resp.GetSkipped(), nil
}
