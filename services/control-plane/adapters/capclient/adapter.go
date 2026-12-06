package capclient

import (
	"context"

	"staffbot/services/control-plane/app"
)

// Adapter 把 gRPC 客户端适配成 app.Skills 端口（装配根只认端口，不认实现）。
type Adapter struct{ C *Client }

func (a *Adapter) ListSkills(ctx context.Context, tenantID string, names []string) ([]app.SkillView, error) {
	list, err := a.C.ListSkills(ctx, tenantID, names)
	if err != nil {
		return nil, err
	}
	out := make([]app.SkillView, 0, len(list))
	for _, sk := range list {
		out = append(out, app.SkillView{Name: sk.Name, Description: sk.Description, Version: sk.Version})
	}
	return out, nil
}

func (a *Adapter) GetSkill(ctx context.Context, tenantID, name string) (*app.SkillView, error) {
	sk, err := a.C.GetSkill(ctx, tenantID, name)
	if err != nil {
		return nil, err
	}
	return &app.SkillView{Name: sk.Name, Body: sk.Body, Version: sk.Version}, nil
}

func (a *Adapter) UpsertSkill(ctx context.Context, tenantID string, sk app.SkillView, actorID string) error {
	return a.C.UpsertSkill(ctx, tenantID, Skill{
		Name: sk.Name, Description: sk.Description, Body: sk.Body, Version: sk.Version,
	}, actorID)
}

func (a *Adapter) DeleteSkill(ctx context.Context, tenantID, name, actorID string) (bool, error) {
	return a.C.DeleteSkill(ctx, tenantID, name, actorID)
}

var _ app.Skills = (*Adapter)(nil)

// ---------- 本地 bridge 设备（C2） ----------
