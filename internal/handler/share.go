// Package handler 提供分享相关的 HTTP 请求处理。
//
// R-01 v1.2: POST /api/v1/share 包 envelope + 错误响应统一形态;
// GET /s/{id} HTML 渲染不动，改为读 SQLite。
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	githubclient "github.com/starcat-app/starcat-sharing-api/internal/github"
	"github.com/starcat-app/starcat-sharing-api/internal/model"
	"github.com/starcat-app/starcat-sharing-api/internal/store"
)

// ShareHandler 处理分享相关的 HTTP 请求。
type ShareHandler struct {
	store     store.Store
	templates *template.Template
	baseURL   string
	repos     githubclient.RepositoryClient
}

// NewShareHandler 创建分享处理器。
func NewShareHandler(
	s store.Store,
	t *template.Template,
	baseURL string,
	repos githubclient.RepositoryClient,
) *ShareHandler {
	return &ShareHandler{
		store:     s,
		templates: t,
		baseURL:   baseURL,
		repos:     repos,
	}
}

// HandleCreateShareV1 POST /api/v1/share - 创建分享链接（v1 envelope 响应）。
//
// 过期策略（R-01 v1.2）：
//   - data.ExpiresAt 留零值 → store.Upsert 写 NULL → 响应 ExpiresAt=nil → 永不过期
//   - 与设计文档 supports/docs/R-01-sharing-api-改造方案.md §3.1 一致
//     （schema 列 `expires_at TEXT NULL`，null 表示永不过期，nullable 设计）
//   - 当前业务无主动过期需求；如未来需要，应在请求体接受 expires_in 参数后再赋值。
func (h *ShareHandler) HandleCreateShareV1(w http.ResponseWriter, r *http.Request) {
	var req model.ShareRepoRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST",
			"request body decode failed: "+err.Error(), nil)
		return
	}

	if err := h.verifyPublicRepository(r.Context(), &req.Repo); err != nil {
		if errors.Is(err, githubclient.ErrRepositoryUnavailable) {
			writeError(w, http.StatusNotFound, "REPOSITORY_UNAVAILABLE", "Repository is not publicly available.", nil)
		} else {
			writeError(w, http.StatusServiceUnavailable, "REPOSITORY_CHECK_FAILED", "Repository check failed. Try again later.", nil)
		}
		return
	}

	id := store.NewID(8)
	now := time.Now()

	// 留 ExpiresAt 零值 → 落库为 NULL，响应中为 nil
	data := model.ShareData{
		ID:        id,
		Request:   req,
		CreatedAt: now,
	}

	if err := h.store.Upsert(data); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR",
			"failed to save share: "+err.Error(), nil)
		return
	}

	resp := model.ShareCreateResponse{
		ShareURL:  fmt.Sprintf("%s/s/%s", h.baseURL, id),
		ShareID:   id,
		ExpiresAt: nil, // 永不过期
		CreatedAt: now,
	}

	writeJSON(w, resp)
}

// HandleRenderShare GET /s/{id} - 查看分享页面（HTML 渲染，不鉴权）。
func (h *ShareHandler) HandleRenderShare(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	w.Header().Set("Cache-Control", "no-store")

	data, err := h.store.Get(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if err := h.verifyPublicRepository(r.Context(), &data.Request.Repo); err != nil {
		if errors.Is(err, githubclient.ErrRepositoryUnavailable) {
			http.NotFound(w, r)
		} else {
			http.Error(w, "Repository check failed. Try again later.", http.StatusServiceUnavailable)
		}
		return
	}
	// Older clients only sent a name. A fresh public lookup can render public
	// metadata, but it cannot establish the identity of a previous AI snapshot.
	if data.Request.Repo.RepositoryID == 0 {
		owner, name := splitRepoFullName(data.Request.Repo.FullName)
		http.Redirect(w, r, "/r/"+url.PathEscape(owner)+"/"+url.PathEscape(name), http.StatusFound)
		return
	}

	err = h.templates.ExecuteTemplate(w, "share.html", data)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR",
			"template render failed: "+err.Error(), nil)
	}
}

// verifyPublicRepository requires fresh evidence before publishing or rendering
// AI content. The ordinary repository preview cache can outlive a visibility change.
func (h *ShareHandler) verifyPublicRepository(ctx context.Context, repo *model.ShareRepoDTO) error {
	owner, name := splitRepoFullName(repo.FullName)
	if !validRepositoryPath(owner, name) || repo.RepositoryID < 0 {
		return githubclient.ErrRepositoryUnavailable
	}
	preview, err := h.repos.FetchRepository(ctx, owner, name)
	if err != nil {
		return err
	}
	if preview.ID <= 0 || !validRepositoryPath(preview.Owner, preview.Name) ||
		(repo.RepositoryID > 0 && preview.ID != repo.RepositoryID) {
		return githubclient.ErrRepositoryUnavailable
	}
	repo.FullName = preview.FullName
	repo.URL = preview.HTMLURL
	repo.StarsCount = preview.Stars
	repo.ForksCount = preview.Forks
	repo.SubscribersCount = preview.Subscribers
	return nil
}

// splitRepoFullName 解析 "owner/name"；非法格式返回空串。
func splitRepoFullName(fullName string) (owner, name string) {
	fullName = strings.TrimSpace(fullName)
	i := strings.IndexByte(fullName, '/')
	if i <= 0 || i+1 >= len(fullName) {
		return "", ""
	}
	owner = fullName[:i]
	name = fullName[i+1:]
	if strings.Contains(name, "/") || owner == "" || name == "" {
		return "", ""
	}
	return owner, name
}
