package grpc

import (
	"context"

	knowledgev1 "staffbot/contracts/gen/go/staffbot/knowledge/v1"
	"staffbot/services/control-plane/app"
)

// KnowledgeServer 实现 contracts/proto/staffbot/knowledge/v1 的 Retrieve。
// 身份以请求里的 Principal 为准，但 ACL（谁能看哪份资料）在 control-plane 用 DB 判定并下推 SQL，
// 调用方（runtime）不传权限。
type KnowledgeServer struct {
	knowledgev1.UnimplementedKnowledgeServiceServer
	Svc *app.Service
}

func (s *KnowledgeServer) Retrieve(ctx context.Context, req *knowledgev1.RetrieveRequest) (*knowledgev1.RetrieveResponse, error) {
	p := principalFromProto(req.GetPrincipal())
	// chat_type 优先取显式字段（老客户端仍走 metadata_filter，兼容保留）。
	// 群聊时 ACL 收紧为「Caller ∩ Group Scope」，并统计被拦截的命中数。
	chatType := req.GetChatType()
	if chatType == "" {
		chatType = req.GetMetadataFilter()["chat_type"]
	}
	chunks, stats, err := s.Svc.RetrieveScopedGroup(ctx, p, req.GetDatasetIds(), req.GetQuery(),
		int(req.GetTopK()), chatType, req.GetGroupTeam())
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.RetrieveResponse{
		Chunks: make([]*knowledgev1.Chunk, 0, len(chunks)),
		Stats: &knowledgev1.RetrievalStats{
			Candidates: int32(stats.Candidates), AclFiltered: int32(stats.ACLFiltered),
			RerankMs: int32(stats.RerankMS), Degraded: stats.Degraded,
		},
	}
	for _, c := range chunks {
		out.Chunks = append(out.Chunks, &knowledgev1.Chunk{
			ChunkId: c.SourceID, DocId: c.SourceID, DocTitle: c.Title,
			Text: c.Text, Section: c.Heading, Score: c.Score,
		})
	}
	return out, nil
}
