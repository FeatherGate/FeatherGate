package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const providerModelCleanupMinMissingStreak = 5

type ProviderModelCleanupGroup struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type ProviderModelCleanupItem struct {
	ID            int64                       `json:"id"`
	ProviderID    int64                       `json:"provider_id"`
	ProviderName  string                      `json:"provider_name"`
	UpstreamModel string                      `json:"upstream_model"`
	MissingStreak int                         `json:"missing_streak"`
	LastSeenAt    *time.Time                  `json:"last_seen_at"`
	RouteID       *int64                      `json:"route_id"`
	RouteAlias    string                      `json:"route_alias"`
	Groups        []ProviderModelCleanupGroup `json:"groups"`
}

type ProviderModelCleanupPreview struct {
	ProviderID       int64                      `json:"provider_id"`
	MinMissingStreak int                        `json:"min_missing_streak"`
	PreviewToken     string                     `json:"preview_token"`
	Items            []ProviderModelCleanupItem `json:"items"`
	ModelCount       int                        `json:"model_count"`
	RouteCount       int                        `json:"route_count"`
	GroupCount       int                        `json:"group_count"`
	MembershipCount  int                        `json:"membership_count"`
}

func providerModelCleanupScopeError() error {
	return &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "invalid_provider_scope", Message: "provider_id 必须为 0（全部上游）或正整数。"}
}

// The store's SQLite DSN uses _txlock=immediate. Both previewing and deleting
// therefore read one consistent candidate/impact snapshot, and a sync cannot
// recover a candidate between the confirmation check and the deletion.
func providerModelCleanupSnapshot(ctx context.Context, tx *sql.Tx, providerID int64) (ProviderModelCleanupPreview, error) {
	out := ProviderModelCleanupPreview{ProviderID: providerID, MinMissingStreak: providerModelCleanupMinMissingStreak, Items: make([]ProviderModelCleanupItem, 0)}
	if providerID < 0 {
		return out, providerModelCleanupScopeError()
	}
	if providerID > 0 {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM providers WHERE id=?`, providerID).Scan(&exists); err != nil {
			return out, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT pm.id,pm.provider_id,p.name,pm.upstream_model,pm.missing_streak,pm.last_seen_at,r.id,r.route_alias,g.id,g.name,gr.position
FROM provider_models pm JOIN providers p ON p.id=pm.provider_id
LEFT JOIN routes r ON r.provider_model_id=pm.id
LEFT JOIN model_group_routes gr ON gr.route_id=r.id
LEFT JOIN model_groups g ON g.id=gr.group_id
WHERE pm.managed_by_sync=1 AND pm.missing_streak>=? AND (?=0 OR pm.provider_id=?)
ORDER BY pm.id,r.id,g.id`, providerModelCleanupMinMissingStreak, providerID, providerID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	groups := make(map[int64]bool)
	// Include membership ordering in the fingerprint as well as the displayed
	// impact. An administrator must re-preview after editing affected memberships.
	type membership struct{ ModelID, RouteID, GroupID, Position int64 }
	memberships := make([]membership, 0)
	for rows.Next() {
		var item ProviderModelCleanupItem
		var lastSeen, routeID, groupID, position sql.NullInt64
		var alias, groupName sql.NullString
		if err = rows.Scan(&item.ID, &item.ProviderID, &item.ProviderName, &item.UpstreamModel, &item.MissingStreak, &lastSeen, &routeID, &alias, &groupID, &groupName, &position); err != nil {
			return out, err
		}
		if len(out.Items) == 0 || out.Items[len(out.Items)-1].ID != item.ID {
			item.LastSeenAt = nullableTime(lastSeen)
			item.RouteID = optionalInt64(routeID)
			item.RouteAlias = alias.String
			item.Groups = make([]ProviderModelCleanupGroup, 0)
			out.Items = append(out.Items, item)
			if routeID.Valid {
				out.RouteCount++
			}
		}
		if groupID.Valid {
			i := len(out.Items) - 1
			out.Items[i].Groups = append(out.Items[i].Groups, ProviderModelCleanupGroup{ID: groupID.Int64, Name: groupName.String})
			groups[groupID.Int64] = true
			memberships = append(memberships, membership{item.ID, routeID.Int64, groupID.Int64, position.Int64})
			out.MembershipCount++
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if err = rows.Close(); err != nil {
		return out, err
	}
	out.ModelCount = len(out.Items)
	out.GroupCount = len(groups)
	encoded, err := json.Marshal(struct {
		Preview     ProviderModelCleanupPreview
		Memberships []membership
	}{out, memberships})
	if err != nil {
		return out, err
	}
	fingerprint := sha256.Sum256(encoded)
	out.PreviewToken = hex.EncodeToString(fingerprint[:])
	return out, nil
}

func (s *Store) PreviewProviderModelCleanup(ctx context.Context, providerID int64) (ProviderModelCleanupPreview, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderModelCleanupPreview{}, err
	}
	defer tx.Rollback()
	out, err := providerModelCleanupSnapshot(ctx, tx, providerID)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func (s *Store) CleanupProviderModels(ctx context.Context, providerID int64, previewToken string) (ProviderModelCleanupPreview, error) {
	if strings.TrimSpace(previewToken) == "" {
		return ProviderModelCleanupPreview{}, &APIError{Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "cleanup_preview_required", Message: "请先预览待清理模型。"}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderModelCleanupPreview{}, err
	}
	defer tx.Rollback()
	out, err := providerModelCleanupSnapshot(ctx, tx, providerID)
	if err != nil {
		return out, err
	}
	if previewToken != out.PreviewToken {
		return out, &APIError{Status: http.StatusConflict, Type: "invalid_request_error", Code: "cleanup_preview_stale", Message: "待清理模型或关联配置已变化，请刷新清理预览后重新确认。"}
	}
	// Delete exactly the model IDs the administrator previewed. Existing foreign
	// keys remove their routes and memberships while retaining groups and logs.
	for _, item := range out.Items {
		result, deleteErr := tx.ExecContext(ctx, `DELETE FROM provider_models WHERE id=?`, item.ID)
		if deleteErr != nil {
			return out, deleteErr
		}
		deleted, countErr := result.RowsAffected()
		if countErr != nil {
			return out, countErr
		}
		if deleted != 1 {
			return out, errors.New("cleanup candidate was not deleted")
		}
	}
	return out, tx.Commit()
}

func writeProviderModelCleanupError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		notFound(w)
		return
	}
	writeAPIError(w, err)
}

func (s *Server) adminProviderModelCleanupPreview(w http.ResponseWriter, r *http.Request) {
	var providerID int64
	if raw, present := r.URL.Query()["provider_id"]; present {
		var err error
		if len(raw) != 1 {
			writeAPIError(w, providerModelCleanupScopeError())
			return
		}
		providerID, err = strconv.ParseInt(raw[0], 10, 64)
		if err != nil || providerID < 0 {
			writeAPIError(w, providerModelCleanupScopeError())
			return
		}
	}
	out, err := s.store.PreviewProviderModelCleanup(r.Context(), providerID)
	if err != nil {
		writeProviderModelCleanupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) adminProviderModelCleanup(w http.ResponseWriter, r *http.Request) {
	var in *struct {
		ProviderID   json.RawMessage `json:"provider_id"`
		PreviewToken string          `json:"preview_token"`
		Confirm      bool            `json:"confirm"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil || in == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	var providerID int64
	if len(in.ProviderID) > 0 {
		var scope *int64
		if err := json.Unmarshal(in.ProviderID, &scope); err != nil || scope == nil {
			writeAPIError(w, providerModelCleanupScopeError())
			return
		}
		providerID = *scope
	}
	if providerID < 0 {
		writeAPIError(w, providerModelCleanupScopeError())
		return
	}
	if !in.Confirm {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "请确认清理预览中的模型及其路由和模型组成员关系。", "confirmation_required": true})
		return
	}
	out, err := s.store.CleanupProviderModels(r.Context(), providerID, in.PreviewToken)
	if err != nil {
		writeProviderModelCleanupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
