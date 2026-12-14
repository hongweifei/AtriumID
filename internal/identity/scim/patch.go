package scim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// OperationError carries a SCIM scimType for a rejected PATCH operation.
type OperationError struct {
	ScimType string
	Detail   string
}

func (e *OperationError) Error() string { return e.Detail }

// PatchOperation is one SCIM PATCH operation.
type PatchOperation struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

// PatchRequest is the SCIM PatchOp request body.
type PatchRequest struct {
	Schemas    []string         `json:"schemas"`
	Operations []PatchOperation `json:"Operations"`
}

// UserValues are the mutable core User attributes Atrium supports.
type UserValues struct {
	UserName    string
	DisplayName string
	Email       string
	Active      bool
}

// UserChanges records the attributes a PATCH changes. Absent pointers are unchanged.
type UserChanges struct {
	UserName    *string
	DisplayName *string
	Email       *string
	Active      *bool
}

// GroupValues are the mutable core Group attributes Atrium supports.
type GroupValues struct {
	DisplayName string
	Members     []Member
}

// GroupMemberOperation is one ordered membership mutation from a PATCH.
type GroupMemberOperation struct {
	Kind    string // replace, add or remove
	Members []Member
}

// GroupChanges records the attributes a PATCH changes. A nil DisplayName leaves the name
// untouched; member operations must be applied in order.
type GroupChanges struct {
	DisplayName *string
	MemberOps   []GroupMemberOperation
}

// ParsePatch decodes and validates a SCIM PatchOp body.
func ParsePatch(body []byte) ([]PatchOperation, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var request PatchRequest
	if err := decoder.Decode(&request); err != nil {
		return nil, &OperationError{ScimType: "invalidSyntax", Detail: "PATCH 请求无法解析"}
	}
	if len(request.Operations) == 0 {
		return nil, &OperationError{ScimType: "invalidValue", Detail: "PATCH 至少需要一个操作"}
	}
	for index := range request.Operations {
		operation := &request.Operations[index]
		operation.Op = strings.ToLower(strings.TrimSpace(operation.Op))
		operation.Path = strings.TrimSpace(operation.Path)
		switch operation.Op {
		case "add", "replace":
			if len(operation.Value) == 0 {
				return nil, &OperationError{ScimType: "invalidValue", Detail: fmt.Sprintf("第 %d 个操作缺少 value", index+1)}
			}
		case "remove":
			if operation.Path == "" {
				return nil, &OperationError{ScimType: "invalidPath", Detail: "remove 操作必须提供 path"}
			}
		default:
			return nil, &OperationError{ScimType: "invalidSyntax", Detail: fmt.Sprintf("不支持的 PATCH 操作 %q", operation.Op)}
		}
	}
	return request.Operations, nil
}

// ApplyUserPatch applies the supported User PATCH paths: active, name.formatted, emails
// and userName, including as attributes of a path-less value object.
func ApplyUserPatch(current UserValues, operations []PatchOperation) (UserChanges, error) {
	changes := UserChanges{}
	for index := range operations {
		operation := operations[index]
		if operation.Op == "remove" {
			return UserChanges{}, &OperationError{ScimType: "invalidPath", Detail: fmt.Sprintf("不支持移除属性 %q", operation.Path)}
		}
		path := strings.ToLower(operation.Path)
		if path == "" {
			if err := applyUserRoot(&changes, operation.Value); err != nil {
				return UserChanges{}, err
			}
			continue
		}
		switch path {
		case "active":
			value, err := decodeBool(operation.Value)
			if err != nil {
				return UserChanges{}, err
			}
			changes.Active = &value
		case "username":
			value, err := decodeString(operation.Value)
			if err != nil {
				return UserChanges{}, err
			}
			changes.UserName = &value
		case "name", "name.formatted":
			value, err := decodeName(operation.Value)
			if err != nil {
				return UserChanges{}, err
			}
			changes.DisplayName = &value
		case "emails", "emails.value":
			value, err := decodeEmail(operation.Value)
			if err != nil {
				return UserChanges{}, err
			}
			changes.Email = &value
		default:
			return UserChanges{}, &OperationError{ScimType: "invalidPath", Detail: fmt.Sprintf("不支持的 User 属性 %q", operation.Path)}
		}
	}
	return changes, nil
}

func applyUserRoot(changes *UserChanges, raw json.RawMessage) error {
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal(raw, &attributes); err != nil {
		return &OperationError{ScimType: "invalidValue", Detail: "无 path 的 PATCH 值必须是对象"}
	}
	if len(attributes) == 0 {
		return &OperationError{ScimType: "invalidValue", Detail: "PATCH 值对象不能为空"}
	}
	for key, value := range attributes {
		switch strings.ToLower(key) {
		case "schemas":
			continue
		case "active":
			decoded, err := decodeBool(value)
			if err != nil {
				return err
			}
			changes.Active = &decoded
		case "username":
			decoded, err := decodeString(value)
			if err != nil {
				return err
			}
			changes.UserName = &decoded
		case "name":
			decoded, err := decodeName(value)
			if err != nil {
				return err
			}
			changes.DisplayName = &decoded
		case "emails":
			decoded, err := decodeEmail(value)
			if err != nil {
				return err
			}
			changes.Email = &decoded
		default:
			return &OperationError{ScimType: "invalidPath", Detail: fmt.Sprintf("不支持的 User 属性 %q", key)}
		}
	}
	return nil
}

// ApplyGroupPatch applies displayName and members PATCH operations. Member operations are
// returned in request order so the caller can apply them deterministically.
func ApplyGroupPatch(current GroupValues, operations []PatchOperation) (GroupChanges, error) {
	changes := GroupChanges{}
	for index := range operations {
		operation := operations[index]
		path := strings.ToLower(operation.Path)
		if path == "" {
			if operation.Op == "remove" {
				return GroupChanges{}, &OperationError{ScimType: "invalidPath", Detail: "remove 操作必须提供 path"}
			}
			if err := applyGroupRoot(&changes, operation.Value); err != nil {
				return GroupChanges{}, err
			}
			continue
		}
		switch {
		case path == "displayname":
			if operation.Op == "remove" {
				return GroupChanges{}, &OperationError{ScimType: "invalidPath", Detail: "displayName 不能移除"}
			}
			value, err := decodeString(operation.Value)
			if err != nil {
				return GroupChanges{}, err
			}
			changes.DisplayName = &value
		case path == "members":
			members, err := decodeMembers(operation.Value)
			if err != nil {
				return GroupChanges{}, err
			}
			changes.MemberOps = append(changes.MemberOps, GroupMemberOperation{Kind: operation.Op, Members: members})
		case strings.HasPrefix(path, "members["):
			if operation.Op != "remove" {
				return GroupChanges{}, &OperationError{ScimType: "invalidPath", Detail: "带过滤条件的 members 路径仅支持 remove"}
			}
			member, err := parseMemberSelector(operation.Path)
			if err != nil {
				return GroupChanges{}, err
			}
			changes.MemberOps = append(changes.MemberOps, GroupMemberOperation{Kind: "remove", Members: []Member{member}})
		default:
			return GroupChanges{}, &OperationError{ScimType: "invalidPath", Detail: fmt.Sprintf("不支持的 Group 属性 %q", operation.Path)}
		}
	}
	return changes, nil
}

func applyGroupRoot(changes *GroupChanges, raw json.RawMessage) error {
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal(raw, &attributes); err != nil {
		return &OperationError{ScimType: "invalidValue", Detail: "无 path 的 PATCH 值必须是对象"}
	}
	if len(attributes) == 0 {
		return &OperationError{ScimType: "invalidValue", Detail: "PATCH 值对象不能为空"}
	}
	for key, value := range attributes {
		switch strings.ToLower(key) {
		case "schemas":
			continue
		case "displayname":
			decoded, err := decodeString(value)
			if err != nil {
				return err
			}
			changes.DisplayName = &decoded
		case "members":
			members, err := decodeMembers(value)
			if err != nil {
				return err
			}
			changes.MemberOps = append(changes.MemberOps, GroupMemberOperation{Kind: "replace", Members: members})
		default:
			return &OperationError{ScimType: "invalidPath", Detail: fmt.Sprintf("不支持的 Group 属性 %q", key)}
		}
	}
	return nil
}

func parseMemberSelector(path string) (Member, error) {
	trimmed := strings.TrimSpace(path)
	open := strings.IndexByte(trimmed, '[')
	closeIndex := strings.IndexByte(trimmed, ']')
	if open < 0 || closeIndex < open {
		return Member{}, &OperationError{ScimType: "invalidPath", Detail: "members 过滤条件不完整"}
	}
	remaining := strings.TrimSpace(trimmed[closeIndex+1:])
	if remaining != "" && !strings.EqualFold(remaining, ".value") {
		return Member{}, &OperationError{ScimType: "invalidPath", Detail: "members 过滤条件只支持 value"}
	}
	expression := strings.TrimSpace(trimmed[open+1 : closeIndex])
	if !strings.HasPrefix(strings.ToLower(expression), "value") {
		return Member{}, &OperationError{ScimType: "invalidPath", Detail: "members 过滤条件必须使用 value eq"}
	}
	expression = strings.TrimSpace(expression[len("value"):])
	if !strings.HasPrefix(strings.ToLower(expression), "eq") {
		return Member{}, &OperationError{ScimType: "invalidPath", Detail: "members 过滤条件必须使用 value eq"}
	}
	expression = strings.TrimSpace(expression[len("eq"):])
	if expression == "" {
		return Member{}, &OperationError{ScimType: "invalidPath", Detail: "members 过滤条件缺少用户标识"}
	}
	if expression[0] == '"' {
		value, _, err := readValue(expression, 0)
		if err != nil {
			return Member{}, &OperationError{ScimType: "invalidPath", Detail: "members 过滤条件的引号不完整"}
		}
		return Member{Value: value}, nil
	}
	return Member{Value: expression}, nil
}

func decodeString(raw json.RawMessage) (string, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", &OperationError{ScimType: "invalidValue", Detail: "属性值必须是字符串"}
	}
	return value, nil
}

func decodeBool(raw json.RawMessage) (bool, error) {
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, &OperationError{ScimType: "invalidValue", Detail: "active 必须是布尔值"}
	}
	return value, nil
}

func decodeName(raw json.RawMessage) (string, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err == nil {
		return value, nil
	}
	var object struct {
		Formatted string `json:"formatted"`
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", &OperationError{ScimType: "invalidValue", Detail: "name.formatted 必须是字符串或 name 对象"}
	}
	return object.Formatted, nil
}

func decodeEmail(raw json.RawMessage) (string, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err == nil {
		if strings.TrimSpace(value) == "" {
			return "", &OperationError{ScimType: "invalidValue", Detail: "email 不能为空"}
		}
		return value, nil
	}
	var single Email
	if err := json.Unmarshal(raw, &single); err == nil && single.Value != "" {
		return single.Value, nil
	}
	var many []Email
	if err := json.Unmarshal(raw, &many); err != nil || len(many) == 0 {
		return "", &OperationError{ScimType: "invalidValue", Detail: "emails 必须包含至少一个邮箱"}
	}
	for _, email := range many {
		if email.Primary && strings.TrimSpace(email.Value) != "" {
			return email.Value, nil
		}
	}
	if strings.TrimSpace(many[0].Value) == "" {
		return "", &OperationError{ScimType: "invalidValue", Detail: "emails 必须包含至少一个邮箱"}
	}
	return many[0].Value, nil
}

func decodeMembers(raw json.RawMessage) ([]Member, error) {
	var many []Member
	if err := json.Unmarshal(raw, &many); err != nil {
		var single Member
		if err := json.Unmarshal(raw, &single); err != nil {
			return nil, &OperationError{ScimType: "invalidValue", Detail: "members 必须是成员数组"}
		}
		many = []Member{single}
	}
	for _, member := range many {
		if strings.TrimSpace(member.Value) == "" {
			return nil, &OperationError{ScimType: "invalidValue", Detail: "members 条目缺少 value"}
		}
	}
	return many, nil
}
