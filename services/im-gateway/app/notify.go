package app

import (
	"context"
	"errors"
	"strings"

	"staffbot/kit/idgen"
	"staffbot/services/im-gateway/adapter"
	"staffbot/services/im-gateway/domain"
)

// ErrNotSupported 表示当前渠道适配器没有该能力（例如钉钉不支持机器人自助入群）。
var ErrNotSupported = errors.New("notify: 当前渠道不支持该操作")

// NotifyInput 是控制面推送的通知（审批提交/结果）。
type NotifyInput struct {
	TenantID  string
	ChannelID string
	ChatID    string
	MemberID  string
	Title     string
	Body      string
	URL       string
}

// Notify 把一条通知发到指定渠道：
//   - 有 member_id 时按 im.binding 反查 provider_user_id，定向私聊（找不到绑定 → 409，不降级群发）。
//   - 无 member_id 时发到 chat_id 指定的群（机器人已加入的群）。
func (s *Service) Notify(ctx context.Context, in NotifyInput) error {
	if strings.TrimSpace(in.ChannelID) == "" {
		return errors.New("notify: channel_id 必填")
	}
	ch, err := s.Store.GetChannel(ctx, in.ChannelID)
	if err != nil {
		return domain.ErrNotFound
	}
	if ch.TenantID != in.TenantID {
		return domain.ErrNotFound
	}
	cfg, err := s.channelConfig(ch)
	if err != nil {
		return err
	}
	ad, ok := s.Reg.Get(ch.Provider)
	if !ok {
		return errors.New("notify: 渠道类型不支持")
	}
	chatID := in.ChatID
	if in.MemberID != "" {
		b, err := s.Store.MemberByID(ctx, in.TenantID, in.ChannelID, in.MemberID)
		if err != nil {
			// 显式失败：绝不静默改成群发，也不退回服务账号。
			return err
		}
		chatID = b.ProviderUserID
	}
	if chatID == "" {
		return errors.New("notify: 缺少 chat_id 或成员绑定")
	}
	msg := adapter.OutboundMsg{
		ChatID: chatID,
		Text:   in.Title + "\n" + in.Body,
		Card: &adapter.Card{Title: in.Title, Body: in.Body,
			Buttons: []adapter.Button{{ID: "open", Text: "打开审批中心", Value: map[string]string{"url": in.URL}}}},
	}
	if in.MemberID != "" {
		// 定向私聊的 chatID 是成员在 IM 侧的 open_id（不是群 chat_id）：口径必须一起给，
		// 否则飞书会把 ou_xxx 当群 id 拒掉 —— 调用方以为发了，用户一条都收不到。
		msg.ReceiveIDType = "open_id"
	}
	// 发送失败必须上浮：静默吞掉的错误会让「审批通知已发出」变成一句谎话。
	return s.send(ctx, ad, cfg, ch, chatID, "", "", "", msg)
}

// ChatGroups 列出机器人已加入的群（供控制台选择通知出口）。
func (s *Service) ChatGroups(ctx context.Context, tenantID, channelID string) ([]domain.ChatGroup, error) {
	return s.Store.ListChatGroups(ctx, tenantID, channelID)
}

// SaveChatGroup 登记/更新一个群。渠道必须属于本租户，否则会留下一行指向别人渠道的孤儿登记。
func (s *Service) SaveChatGroup(ctx context.Context, g *domain.ChatGroup) (*domain.ChatGroup, error) {
	if strings.TrimSpace(g.ChannelID) == "" || strings.TrimSpace(g.ChatID) == "" {
		return nil, errors.New("notify: channel_id 与 chat_id 必填")
	}
	if ch, err := s.Store.GetChannel(ctx, g.ChannelID); err != nil || ch.TenantID != g.TenantID {
		return nil, domain.ErrNotFound
	}
	if g.ID == "" {
		g.ID = idgen.New()
	}
	if err := s.Store.UpsertChatGroup(ctx, g); err != nil {
		return nil, err
	}
	return g, nil
}

// JoinChatGroup 让机器人以应用身份加入一个群，成功后顺手登记（登记即事实，不登记看不见的群）。
// 适配器不支持入群（钉钉/Webhook）→ ErrNotSupported，绝不假装成功。
func (s *Service) JoinChatGroup(ctx context.Context, tenantID, channelID, chatID, name string) (*domain.ChatGroup, error) {
	ch, err := s.Store.GetChannel(ctx, channelID)
	if err != nil || ch.TenantID != tenantID {
		return nil, domain.ErrNotFound
	}
	ad, ok := s.Reg.Get(ch.Provider)
	if !ok {
		return nil, ErrNotSupported
	}
	joiner, ok := ad.(adapter.GroupJoiner)
	if !ok {
		return nil, ErrNotSupported
	}
	cfg, err := s.channelConfig(ch)
	if err != nil {
		return nil, err
	}
	if err := joiner.JoinGroup(ctx, cfg, chatID); err != nil {
		return nil, err
	}
	g := &domain.ChatGroup{ID: idgen.New(), TenantID: tenantID, ChannelID: channelID,
		ChatID: chatID, Name: strings.TrimSpace(name), RequireMention: true}
	if err := s.Store.UpsertChatGroup(ctx, g); err != nil {
		return nil, err
	}
	return g, nil
}

// DeleteChatGroup 删除群登记。
func (s *Service) DeleteChatGroup(ctx context.Context, tenantID, id string) error {
	return s.Store.DeleteChatGroup(ctx, tenantID, id)
}

// ListMyBindings 列出我在各渠道的绑定身份（没有绑定返回空数组）。
// 复用 domain.Binding（已带 json tag），只补 provider 供前端显示渠道类型。
func (s *Service) ListMyBindings(ctx context.Context, tenantID, memberID string) ([]domain.Binding, error) {
	chs, err := s.Store.ListChannels(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := []domain.Binding{}
	for _, ch := range chs {
		b, err := s.Store.MemberByID(ctx, tenantID, ch.ID, memberID)
		if err != nil {
			continue
		}
		b.Provider = ch.Provider
		out = append(out, *b)
	}
	return out, nil
}

// BoundMembers 批量查绑定状态（cp 的「催办候选」要如实标注谁没绑 IM）。
// 查不到就是「没绑」——返回空集合，让调用方按未绑定展示，绝不在这里静默吞掉。
func (s *Service) BoundMembers(ctx context.Context, tenantID string, memberIDs []string) ([]string, error) {
	if len(memberIDs) > 200 {
		memberIDs = memberIDs[:200]
	}
	return s.Store.BoundMembers(ctx, tenantID, memberIDs)
}

// NotifyMemberInput 是不指定渠道的定向私聊（催办）：由 im-gateway 自己挑该成员最近的有效绑定。
type NotifyMemberInput struct {
	TenantID string
	MemberID string
	Title    string
	Body     string
	URL      string
}

// NotifyMember 直接给成员发私聊。未绑定返回 domain.ErrNotFound（上层据此报「对方未绑定 IM」）。
func (s *Service) NotifyMember(ctx context.Context, in NotifyMemberInput) error {
	if strings.TrimSpace(in.MemberID) == "" {
		return errors.New("notify-member: member_id 必填")
	}
	b, err := s.Store.AnyBindingByMember(ctx, in.TenantID, in.MemberID)
	if err != nil {
		return err // 未绑定 → domain.ErrNotFound，绝不退回群发/服务账号
	}
	ch, err := s.Store.GetChannel(ctx, b.ChannelID)
	if err != nil {
		return domain.ErrNotFound
	}
	if ch.TenantID != in.TenantID {
		return domain.ErrNotFound
	}
	cfg, err := s.channelConfig(ch)
	if err != nil {
		return err
	}
	ad, ok := s.Reg.Get(ch.Provider)
	if !ok {
		return errors.New("notify-member: 渠道类型不支持")
	}
	msg := adapter.OutboundMsg{
		ChatID: b.ProviderUserID,
		Text:   notifyMemberText(in.Title, in.Body),
		Card: &adapter.Card{Title: in.Title, Body: in.Body,
			Buttons: []adapter.Button{{ID: "open", Text: "去处理", Value: map[string]string{"url": in.URL}}}},
		// 私聊收件人是 open_id（不是 chat_id），飞书按 receive_id_type 解释这个 id。
		ReceiveIDType: "open_id",
	}
	return s.send(ctx, ad, cfg, ch, msg.ChatID, "", "", "", msg)
}

// notifyMemberText 把标题与正文拼成两行纯文本（卡片不支持时也能读）。
func notifyMemberText(title, body string) string { return title + "\n" + body }

// BindGroupTeam 绑定/解绑群的归属部门。
//
// 校验顺序：渠道属于本租户 → 群已登记（未登记的群绑部门没有意义，也不会被入站逻辑读到）
// → 团队名在权威字典里（拼错会让群静默只能看公开资料，用户会误以为「资料没同步」）。
func (s *Service) BindGroupTeam(ctx context.Context, tenantID, memberID, channelID, chatID, team string) error {
	team = strings.TrimSpace(team)
	if strings.TrimSpace(channelID) == "" || strings.TrimSpace(chatID) == "" {
		return errors.New("notify: channel_id 与 chat_id 必填")
	}
	if team != "" {
		names, err := s.CP.TeamNames(ctx, tenantID)
		if err != nil {
			return errors.New("notify: 读取分组字典失败，暂不能绑定")
		}
		ok := false
		for _, n := range names {
			if n == team {
				ok = true
				break
			}
		}
		if !ok {
			return errors.New("notify: 分组「" + team + "」不存在")
		}
	}
	return s.Store.BindGroupTeam(ctx, tenantID, channelID, chatID, team, memberID)
}
