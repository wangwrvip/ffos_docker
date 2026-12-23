package main

import (
	"context"
	"net/http"
	"strings"
)

// contextKey 是本包自定义的 context 键类型，避免与其它包的键冲突。
type contextKey string

// userContextKey 保存已通过管理员鉴权的用户名。
const userContextKey contextKey = "ffos.user"

// withUser 把用户名写入请求 context，供后续处理器记录操作者等使用。
func withUser(ctx context.Context, user string) context.Context {
	return context.WithValue(ctx, userContextKey, user)
}

// userFromContext 从请求 context 取出用户名；不存在时返回空字符串。
func userFromContext(ctx context.Context) string {
	if user, ok := ctx.Value(userContextKey).(string); ok {
		return user
	}
	return ""
}

// requireAdmin 包装处理器，执行管理员身份校验：
//   - 身份头由 ffos 网关注入，这里只信任网关注入的 X-Ffos-User / X-Ffos-Role；
//   - 缺少 X-Ffos-Role 视为未认证（401 AUTH_REQUIRED）；
//   - 角色存在但不是 admin 返回 403 FORBIDDEN；
//   - 角色为 admin 但缺少 X-Ffos-User 仍视为未认证（401 AUTH_REQUIRED）；
//   - 校验通过后把用户名写入 context 再调用 next。
func requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role := strings.TrimSpace(r.Header.Get("X-Ffos-Role"))
		user := strings.TrimSpace(r.Header.Get("X-Ffos-User"))

		// 没有角色头：不是管理员身份，也缺少完整的认证信息。
		if role == "" {
			writeError(w, http.StatusUnauthorized, "AUTH_REQUIRED", "authentication required")
			return
		}
		// 显式带了非管理员角色：已认证但越权，返回 403。
		if role != "admin" {
			writeError(w, http.StatusForbidden, "FORBIDDEN", "admin role required")
			return
		}
		// 角色为 admin 但缺少用户名：身份头不完整，按未认证处理。
		if user == "" {
			writeError(w, http.StatusUnauthorized, "AUTH_REQUIRED", "authentication required")
			return
		}

		next(w, r.WithContext(withUser(r.Context(), user)))
	}
}
