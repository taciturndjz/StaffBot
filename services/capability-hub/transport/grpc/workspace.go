package grpc

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	capabilityv1 "staffbot/contracts/gen/go/staffbot/capability/v1"
	"staffbot/services/capability-hub/app"
	"staffbot/services/capability-hub/domain"
)

// WorkspaceService 实现（单 owner 在 capability-hub：cp 只做鉴权与代理）。
func (s *Server) SyncInputs(ctx context.Context, req *capabilityv1.SyncInputsRequest) (*capabilityv1.SyncInputsResponse, error) {
	files := make([]app.WorkspaceFile, 0, len(req.GetFiles()))
	for _, f := range req.GetFiles() {
		files = append(files, app.WorkspaceFile{
			ObjectKey: f.GetObjectKey(), Filename: f.GetFilename(),
			ContentType: f.GetContentType(), Size: f.GetSizeBytes(), SHA256: f.GetSha256(),
		})
	}
	paths, skipped, total, err := s.Svc.SyncInputs(ctx, req.GetTenantId(), req.GetWorkspaceId(), files)
	if err != nil {
		return nil, toStatus(err)
	}
	return &capabilityv1.SyncInputsResponse{Paths: paths, Skipped: skipped, TotalBytes: total}, nil
}

func (s *Server) CollectOutputs(ctx context.Context, req *capabilityv1.CollectOutputsRequest) (*capabilityv1.CollectOutputsResponse, error) {
	files, skipped, err := s.Svc.CollectOutputs(ctx, req.GetTenantId(), req.GetWorkspaceId(), req.GetRunId())
	if err != nil {
		return nil, toStatus(err)
	}
	out := make([]*capabilityv1.WorkspaceFile, 0, len(files))
	for _, f := range files {
		out = append(out, &capabilityv1.WorkspaceFile{
			ObjectKey: f.ObjectKey, Filename: f.Filename, ContentType: f.ContentType,
			SizeBytes: f.Size, Sha256: f.SHA256,
		})
	}
	return &capabilityv1.CollectOutputsResponse{Files: out, Skipped: skipped}, nil
}

// toStatus 把 domain 的 business/fatal 映射成 gRPC 码（cp 据此决定 4xx/5xx）。
func toStatus(err error) error {
	var te *domain.ToolError
	if ok := asToolError(err, &te); ok {
		if te.Kind == domain.ErrBusiness {
			return status.Error(codes.InvalidArgument, te.Msg)
		}
		return status.Error(codes.Internal, te.Msg)
	}
	return status.Error(codes.Internal, err.Error())
}

func asToolError(err error, out **domain.ToolError) bool {
	te, ok := err.(*domain.ToolError)
	if ok {
		*out = te
	}
	return ok
}
