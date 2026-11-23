package handler

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	githubclient "github.com/starcat-app/starcat-sharing-api/internal/github"
	"github.com/starcat-app/starcat-sharing-api/internal/model"
	"github.com/starcat-app/starcat-sharing-api/internal/store"
)

type fakeRepoClient struct {
	id          int64
	stars       int
	forks       int
	subscribers int
	err         error
	calls       int
}

func (f *fakeRepoClient) FetchRepository(ctx context.Context, owner, name string) (model.RepositoryPreview, error) {
	f.calls++
	if f.err != nil {
		return model.RepositoryPreview{}, f.err
	}
	return model.RepositoryPreview{
		ID:          f.id,
		Owner:       owner,
		Name:        name,
		FullName:    owner + "/" + name,
		HTMLURL:     "https://github.com/" + owner + "/" + name,
		Stars:       f.stars,
		Forks:       f.forks,
		Subscribers: f.subscribers,
	}, nil
}

type memoryShareStore struct {
	data map[string]model.ShareData
}

func (m *memoryShareStore) Upsert(data model.ShareData) error {
	if m.data == nil {
		m.data = map[string]model.ShareData{}
	}
	m.data[data.ID] = data
	return nil
}

func (m *memoryShareStore) Get(id string) (*model.ShareData, error) {
	d, ok := m.data[id]
	if !ok {
		return nil, errors.New("not found")
	}
	copy := d
	return &copy, nil
}

func (m *memoryShareStore) CountShares() (int, error) { return len(m.data), nil }

func (m *memoryShareStore) GetShareStats(time.Time) (store.ShareStats, error) {
	return store.ShareStats{TotalShares: len(m.data)}, nil
}

func (m *memoryShareStore) ListShareActivity(string, int) ([]store.ShareActivity, error) {
	return nil, nil
}

func (m *memoryShareStore) Close() error { return nil }

func TestCreateShareRefreshesLiveMetrics(t *testing.T) {
	store := &memoryShareStore{}
	repos := &fakeRepoClient{id: 42, stars: 900, forks: 60, subscribers: 21}
	h := NewShareHandler(store, template.New("x"), "https://starcat.ink", repos)

	body := `{
		"repo": {
			"repository_id": 42,
			"full_name": "tjhorner/upsy-desky",
			"stars_count": 817,
			"forks_count": 54,
			"subscribers_count": 0,
			"topics": [],
			"url": "https://github.com/tjhorner/upsy-desky"
		},
		"ai_summary": {
			"one_liner": "desk",
			"summary": "## 概述\n\nok",
			"platforms": [],
			"suitable_for": [],
			"strengths": [],
			"risks": [],
			"suggested_tags": []
		}
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/share", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.HandleCreateShareV1(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if repos.calls != 1 {
		t.Fatalf("expected 1 github fetch, got %d", repos.calls)
	}
	for _, d := range store.data {
		if d.Request.Repo.StarsCount != 900 || d.Request.Repo.ForksCount != 60 || d.Request.Repo.SubscribersCount != 21 {
			t.Fatalf("metrics not refreshed: %+v", d.Request.Repo)
		}
	}
}

func TestRenderShareRefreshesMetricsWithoutWritingStore(t *testing.T) {
	store := &memoryShareStore{data: map[string]model.ShareData{
		"abc12345": {
			ID: "abc12345",
			Request: model.ShareRepoRequest{
				Repo: model.ShareRepoDTO{
					RepositoryID:     42,
					FullName:         "tjhorner/upsy-desky",
					StarsCount:       817,
					ForksCount:       54,
					SubscribersCount: 0,
					URL:              "https://github.com/tjhorner/upsy-desky",
				},
				AISummary: model.ShareAISummaryDTO{OneLiner: "desk", Summary: "ok"},
			},
			CreatedAt: time.Now(),
		},
	}}
	tmpl := template.Must(template.New("share.html").Parse(
		`STARS={{.Request.Repo.StarsCount}} FORKS={{.Request.Repo.ForksCount}} WATCH={{.Request.Repo.SubscribersCount}}`,
	))
	repos := &fakeRepoClient{id: 42, stars: 901, forks: 61, subscribers: 22}
	h := NewShareHandler(store, tmpl, "https://starcat.ink", repos)

	req := httptest.NewRequest(http.MethodGet, "/s/abc12345", nil)
	req.SetPathValue("id", "abc12345")
	rr := httptest.NewRecorder()
	h.HandleRenderShare(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "STARS=901") ||
		!strings.Contains(rr.Body.String(), "FORKS=61") ||
		!strings.Contains(rr.Body.String(), "WATCH=22") {
		t.Fatalf("body=%q", rr.Body.String())
	}
	// 方案 A：不回写 DB，快照保持创建时数字。
	stored := store.data["abc12345"].Request.Repo
	if stored.StarsCount != 817 || stored.ForksCount != 54 || stored.SubscribersCount != 0 {
		t.Fatalf("store should stay snapshot: %+v", stored)
	}
}

func TestRenderShareRequiresCurrentPublicIdentity(t *testing.T) {
	store := &memoryShareStore{data: map[string]model.ShareData{
		"abc12345": {
			ID: "abc12345",
			Request: model.ShareRepoRequest{
				Repo: model.ShareRepoDTO{
					RepositoryID:     42,
					FullName:         "tjhorner/upsy-desky",
					StarsCount:       817,
					ForksCount:       54,
					SubscribersCount: 3,
					URL:              "https://github.com/tjhorner/upsy-desky",
				},
				AISummary: model.ShareAISummaryDTO{OneLiner: "desk", Summary: "ok"},
			},
			CreatedAt: time.Now(),
		},
	}}
	tmpl := template.Must(template.New("share.html").Parse(
		`STARS={{.Request.Repo.StarsCount}} WATCH={{.Request.Repo.SubscribersCount}}`,
	))
	repos := &fakeRepoClient{id: 42}
	h := NewShareHandler(store, tmpl, "https://starcat.ink", repos)

	req := httptest.NewRequest(http.MethodGet, "/s/abc12345", nil)
	req.SetPathValue("id", "abc12345")
	for _, tc := range []struct {
		name string
		id   int64
		err  error
		code int
	}{
		{"temporary", 42, errors.New("timeout"), http.StatusServiceUnavailable},
		{"gone", 42, githubclient.ErrRepositoryUnavailable, http.StatusNotFound},
		{"reused path", 43, nil, http.StatusNotFound},
		{"restored", 42, nil, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repos.id, repos.err = tc.id, tc.err
			rr := httptest.NewRecorder()
			h.HandleRenderShare(rr, req)
			if rr.Code != tc.code || rr.Header().Get("Cache-Control") != "no-store" ||
				(rr.Code != http.StatusOK && strings.Contains(rr.Body.String(), "STARS=")) {
				t.Fatalf("status=%d body=%q", rr.Code, rr.Body.String())
			}
		})
	}
	if store.data["abc12345"].Request.Repo.StarsCount != 817 {
		t.Fatal("stored snapshot was mutated")
	}
}

func TestLegacyShareWithUnverifiedIdentityOnlyShowsPublicPreview(t *testing.T) {
	stored := &memoryShareStore{data: map[string]model.ShareData{
		"legacy": {
			Request: model.ShareRepoRequest{
				Repo:      model.ShareRepoDTO{FullName: "example/project"},
				AISummary: model.ShareAISummaryDTO{Summary: "Historical content"},
			},
		},
	}}
	repos := &fakeRepoClient{id: 43}
	tmpl := template.Must(template.New("share.html").Parse(`{{.Request.AISummary.Summary}}`))
	handler := NewShareHandler(stored, tmpl, "https://starcat.ink", repos)
	request := httptest.NewRequest(http.MethodGet, "/s/legacy", nil)
	request.SetPathValue("id", "legacy")
	response := httptest.NewRecorder()

	handler.HandleRenderShare(response, request)

	if response.Code != http.StatusFound || response.Header().Get("Location") != "/r/example/project" ||
		strings.Contains(response.Body.String(), "Historical content") {
		t.Fatalf("status=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
}

func TestSplitRepoFullName(t *testing.T) {
	o, n := splitRepoFullName("a/b")
	if o != "a" || n != "b" {
		t.Fatalf("got %q %q", o, n)
	}
	o, n = splitRepoFullName("bad")
	if o != "" || n != "" {
		t.Fatalf("want empty, got %q %q", o, n)
	}
}
