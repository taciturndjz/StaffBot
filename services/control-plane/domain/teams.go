package domain

import "strings"

// Team 是租户级权威分组字典的一行（成员归属以 cp.member.team_name 冗余保存）。
// 扁平一层：没有父子关系与职级。
type Team struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	LeaderID    string `json:"leader_id,omitempty"`
	LeaderName  string `json:"leader_name,omitempty"`
	MemberCount int    `json:"member_count"`
}

// teamReserved 是禁止用作分组名的保留词（避免用系统角色名冒充分组）。
var teamReserved = []string{"系统", "系统管理员", "企业管理员", "团队管理员", "全员", "admin", "root"}

// teamForbiddenRunes 是分组名里不允许出现的符号（含路径分隔符与标签括号）。
const teamForbiddenRunes = "/\\<>"

// NormalizeTeamName 去首尾空格并收缩内部连续空白。
func NormalizeTeamName(name string) string {
	return strings.Join(strings.Fields(name), " ")
}

// ValidateTeamName 校验分组名：2~40 字符、非保留词、不含控制字符与路径符号。
func ValidateTeamName(name string) error {
	n := NormalizeTeamName(name)
	if l := len([]rune(n)); l < 2 || l > 40 {
		return ErrTeamNameInvalid
	}
	if strings.ContainsAny(n, "\t\r\n") || strings.ContainsAny(n, teamForbiddenRunes) {
		return ErrTeamNameInvalid
	}
	for _, bad := range teamReserved {
		if strings.EqualFold(n, bad) {
			return ErrTeamNameReserved
		}
	}
	return nil
}

// TeamError 是分组相关的结构化错误，由 app 层映射为稳定的 SB 错误码。
type TeamError struct {
	Code    string
	Message string
}

func (e *TeamError) Error() string { return e.Code + " " + e.Message }

var (
	// ErrTeamNameInvalid 分组名格式错误（422）。
	ErrTeamNameInvalid = &TeamError{Code: "SB-REQ-1002", Message: "分组名称需为 2~40 个字符，且不能包含路径分隔符或尖括号"}
	// ErrTeamNameReserved 分组名与系统角色冲突（422）。
	ErrTeamNameReserved = &TeamError{Code: "SB-REQ-1002", Message: "该名称与系统角色冲突，请换一个分组名"}
	// ErrTeamUnknown 引用了不存在的分组（422）。
	ErrTeamUnknown = &TeamError{Code: "SB-REQ-1002", Message: "请选择管理员已创建的有效分组"}
	// ErrTeamHasMembers 删除非空分组被拒（409）。
	ErrTeamHasMembers = &TeamError{Code: "SB-CP-1009", Message: "该分组下仍有成员，请先迁移成员"}
)
