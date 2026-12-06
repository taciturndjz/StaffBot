package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"staffbot/kit/secret"
	"staffbot/services/im-gateway/adapter"
	"staffbot/services/im-gateway/domain"
)

// joinStore 为「机器人入群」用例提供最小存储面（其余方法由 embedded interface 兜底）。
type joinStore struct {
	fakeStore
	group *domain.ChatGroup
}

func (s *joinStore) UpsertChatGroup(_ context.Context, g *domain.ChatGroup) error {
	s.group = g
	return nil
}

// joinAdapter 模拟飞书：记录收到的 chat_id，可按需返回错误。
type joinAdapter struct {
	adapter.Feishu
	joined string
	err    error
}

func (j *joinAdapter) JoinGroup(_ context.Context, _ adapter.ChannelConfig, chatID string) error {
	if j.err != nil {
		return j.err
	}
	j.joined = chatID
	return nil
}

// plainAdapter 模拟钉钉：没有 GroupJoiner 能力。
type plainAdapter struct{}

func (plainAdapter) Provider() string { return "dingtalk" }
func (plainAdapter) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{Cards: true}
}
func (plainAdapter) VerifyAndParse(*http.Request, []byte, adapter.ChannelConfig) (*adapter.InboundEvent, error) {
	return nil, errors.New("not used")
}
func (plainAdapter) RenderAndSend(context.Context, adapter.ChannelConfig, adapter.OutboundMsg) (adapter.MessageRef, error) {
	return adapter.MessageRef{}, nil
}

func newJoinService(ch *domain.Channel, ads ...adapter.Adapter) (*Service, *joinStore, *secret.Box) {
	st := &joinStore{}
	st.ch = ch
	box, _ := secret.New("test-key-test-key-test-key-32byte")
	svc := &Service{Store: st, Box: box, Reg: adapter.NewRegistry(ads...),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return svc, st, box
}

// 机器人入群：成功即登记；渠道不支持 / 适配器报错一律显式失败，绝不假装成功。
func TestJoinChatGroupRegistersOnlyOnSuccess(t *testing.T) {
	ctx := context.Background()
	ch := &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "feishu"}

	// 1. 飞书成功 → 写入群登记，且 chat_id 透传给适配器。
	fa := &joinAdapter{}
	svc, st, _ := newJoinService(ch, fa)
	g, err := svc.JoinChatGroup(ctx, "t1", "ch-1", "oc_123", "运维值班群")
	if err != nil || g == nil || st.group == nil {
		t.Fatalf("入群成功后应登记: err=%v group=%v", err, st.group)
	}
	if fa.joined != "oc_123" || st.group.ChatID != "oc_123" || !st.group.RequireMention {
		t.Fatalf("登记内容不正确: joined=%q group=%+v", fa.joined, st.group)
	}

	// 2. 钉钉无入群能力 → ErrNotSupported，且不落登记。
	svc2, st2, _ := newJoinService(ch, plainAdapter{})
	if _, err := svc2.JoinChatGroup(ctx, "t1", "ch-1", "cid_1", ""); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("不支持的渠道应返回 ErrNotSupported，得 %v", err)
	}
	if st2.group != nil {
		t.Fatal("失败时不得登记群")
	}

	// 3. 飞书返回 403（缺 im:chat）→ 原样上报，且不落登记。
	svc3, st3, _ := newJoinService(ch, &joinAdapter{err: errors.New("feishu: 入群失败 code=99991672 缺少 im:chat 权限")})
	_, err = svc3.JoinChatGroup(ctx, "t1", "ch-1", "oc_123", "")
	if err == nil || !strings.Contains(err.Error(), "im:chat") {
		t.Fatalf("飞书错误应原样上报，得 %v", err)
	}
	if st3.group != nil {
		t.Fatal("失败时不得登记群")
	}

	// 4. 跨租户渠道 → 404（不泄露存在性）。
	if _, err := svc.JoinChatGroup(ctx, "t2", "ch-1", "oc_123", ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("跨租户应 404，得 %v", err)
	}
}

// 群登记必须校验渠道归属：别人渠道的 chat_id 不许写进本租户的登记表。
func TestSaveChatGroupRejectsForeignChannel(t *testing.T) {
	ctx := context.Background()
	ch := &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "feishu"}
	svc, st, _ := newJoinService(ch)
	if _, err := svc.SaveChatGroup(ctx, &domain.ChatGroup{TenantID: "t1", ChannelID: "ch-1", ChatID: "oc_1"}); err != nil {
		t.Fatalf("本租户渠道应登记成功: %v", err)
	}
	if st.group == nil || st.group.ChatID != "oc_1" {
		t.Fatalf("登记未落库: %+v", st.group)
	}
	// 渠道不存在 / 属于别的租户 → 404，且不写库。
	st.group = nil
	if _, err := svc.SaveChatGroup(ctx, &domain.ChatGroup{TenantID: "t1", ChannelID: "ch-x", ChatID: "oc_2"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("不存在渠道应 404，得 %v", err)
	}
	ch.TenantID = "t2"
	if _, err := svc.SaveChatGroup(ctx, &domain.ChatGroup{TenantID: "t1", ChannelID: "ch-1", ChatID: "oc_3"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("跨租户渠道应 404，得 %v", err)
	}
	if st.group != nil {
		t.Fatal("失败时不得写库")
	}
}

// dmAdapter 记录出站报文（飞书私聊真实地址不可拦截，这里断言消息构造）。
type dmAdapter struct {
	adapter.Feishu
	got adapter.OutboundMsg
	err error
}

func (d *dmAdapter) RenderAndSend(_ context.Context, _ adapter.ChannelConfig, msg adapter.OutboundMsg) (adapter.MessageRef, error) {
	d.got = msg
	if d.err != nil {
		return adapter.MessageRef{}, d.err
	}
	return adapter.MessageRef{ProviderMessageID: "om_dm"}, nil
}

// 回归：审批/催办通知发不出去时必须上浮错误，且私聊收件人按 open_id 口径发送。
//
// 两个都是「看着成功、实际没送达」的静默失败：前者让 cp 以为通知已发出，
// 后者让飞书把 ou_xxx 当群 id 拒掉（调用方拿到的却是 nil）。
func TestNotifyDMUsesOpenIDAndPropagatesError(t *testing.T) {
	ctx := context.Background()
	ch := &domain.Channel{ID: "ch-1", TenantID: "t1", Provider: "feishu"}
	box, _ := secret.New("test-key-test-key-test-key-32byte")

	st := &fakeStore{ch: ch, bindings: map[string]*domain.Binding{
		"m1": {ChannelID: "ch-1", MemberID: "m1", ProviderUserID: "ou_abc"},
	}}
	st.MemberByIDFunc = func(_, _, _ string) (*domain.Binding, error) {
		return &domain.Binding{ChannelID: "ch-1", MemberID: "m1", ProviderUserID: "ou_abc"}, nil
	}
	ad := &dmAdapter{}
	svc := New(st, box, nil, nil, adapter.NewRegistry(ad), "t1", "http://gw", nil)

	if err := svc.NotifyMember(ctx, NotifyMemberInput{TenantID: "t1", MemberID: "m1", Title: "催办", Body: "请处理"}); err != nil {
		t.Fatalf("NotifyMember: %v", err)
	}
	if ad.got.ChatID != "ou_abc" || ad.got.ReceiveIDType != "open_id" {
		t.Fatalf("私聊必须按 open_id 口径发送: chat=%q type=%q", ad.got.ChatID, ad.got.ReceiveIDType)
	}

	// 发送失败 → 必须上浮（Notify 之前把 s.send 的错误吞了）。
	ad.err = errors.New("feishu 500")
	if err := svc.Notify(ctx, NotifyInput{TenantID: "t1", ChannelID: "ch-1", MemberID: "m1", Title: "审批", Body: "待处理"}); err == nil {
		t.Fatal("发送失败必须返回错误，不能静默成功")
	} else if !strings.Contains(err.Error(), "500") {
		t.Fatalf("应原样上报适配器错误: %v", err)
	}
}
