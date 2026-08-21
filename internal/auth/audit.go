package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

type auditExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func appendAudit(ctx context.Context, executor auditExecutor, now int64, actorID *string, eventType, outcome, resourceType, resourceID string, meta RequestMeta, details map[string]any) error {
	redacted, err := json.Marshal(redactMap(details))
	if err != nil {
		redacted = []byte(`{"serialization_error":true}`)
	}
	var actor any
	if actorID != nil && *actorID != "" {
		actor = *actorID
	}
	_, err = executor.ExecContext(ctx, `
INSERT INTO audit_logs (
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		actor, eventType, outcome, resourceType, resourceID,
		truncate(meta.RequestID, 128), truncate(meta.RemoteAddr, 256), string(redacted), now,
	)
	return err
}

func redactMap(input map[string]any) map[string]any {
	if input == nil {
		return map[string]any{}
	}
	result := make(map[string]any, len(input))
	for key, value := range input {
		if sensitiveAuditKey(key) {
			result[key] = "[REDACTED]"
			continue
		}
		switch nested := value.(type) {
		case map[string]any:
			result[key] = redactMap(nested)
		case []any:
			items := make([]any, len(nested))
			for index, item := range nested {
				if object, ok := item.(map[string]any); ok {
					items[index] = redactMap(object)
				} else {
					items[index] = item
				}
			}
			result[key] = items
		default:
			result[key] = value
		}
	}
	return result
}

func sensitiveAuditKey(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "-", "_"), " ", "_"))
	for _, fragment := range []string{"password", "token", "secret", "cookie", "authorization", "api_key", "apikey"} {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return false
}

func truncate(value string, maximum int) string {
	if len(value) <= maximum {
		return value
	}
	return value[:maximum]
}
