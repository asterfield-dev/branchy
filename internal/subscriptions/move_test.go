// SPDX-License-Identifier: Apache-2.0
package subscriptions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"branchy/internal/db"
	"branchy/internal/github"
	"branchy/internal/oauth"
	"branchy/internal/webhooks"
)

const (
	webhookSecret = "webhook-secret"
	oldAddress    = "https://old.test/webhooks/github"
)

func TestMoveWebhooksMovesEachOnceAndNoFailureStopsTheRest(t *testing.T) {
	here := branchyAt(t, webhookSecret)
	gh := newFakeGitHub(t)
	gh.hooks["acme/one"] = []fakeHook{{ID: 1, URL: oldAddress, Secret: webhookSecret, Events: []string{"push"}, Active: true}, {ID: 90, URL: "https://ci.test/hook"}}
	gh.hooks["acme/two"] = []fakeHook{{ID: 2, URL: oldAddress, Secret: webhookSecret, Events: []string{"release"}}}
	gh.hooks["acme/three"] = []fakeHook{{ID: 3, URL: oldAddress, Secret: webhookSecret, Events: []string{"push"}, Active: true}}
	gh.broken["acme/two"] = http.StatusBadGateway
	store := newFakeStore(t,
		db.RepoHook{GitHubRepoID: 10, RepoFullName: "acme/one", HookID: 1, Events: []string{"push"}, PayloadURL: oldAddress},
		db.RepoHook{GitHubRepoID: 20, RepoFullName: "acme/two", HookID: 2, Events: []string{"release"}, PayloadURL: oldAddress},
		// The record of an address from before the old one, as a move by hand leaves it.
		db.RepoHook{GitHubRepoID: 30, RepoFullName: "acme/three", HookID: 3, Events: []string{"push"}, PayloadURL: "https://older.test/webhooks/github"},
	)
	service := moveService(here, gh, store)

	left, err := service.moveWebhooks(context.Background())
	if err != nil || left != 1 {
		t.Fatalf("first round: left = %d, err = %v, want the broken one left", left, err)
	}
	gh.wants(t, "acme/one", fakeHook{ID: 1, URL: service.payloadURL(), Secret: webhookSecret, Events: []string{"push"}, Active: true}, fakeHook{ID: 90, URL: "https://ci.test/hook"})
	gh.wants(t, "acme/two", fakeHook{ID: 2, URL: oldAddress, Secret: webhookSecret, Events: []string{"release"}})
	gh.wants(t, "acme/three", fakeHook{ID: 3, URL: service.payloadURL(), Secret: webhookSecret, Events: []string{"push"}, Active: true})

	delete(gh.broken, "acme/two")
	gh.changes = nil
	if left, err = service.moveWebhooks(context.Background()); err != nil || left != 0 {
		t.Fatalf("second round: left = %d, err = %v", left, err)
	}
	// A webhook somebody turned off on GitHub stays off.
	gh.wants(t, "acme/two", fakeHook{ID: 2, URL: service.payloadURL(), Secret: webhookSecret, Events: []string{"release"}})
	if want := []string{"PATCH /repos/acme/two/hooks/2/config"}; !slices.Equal(gh.changes, want) {
		t.Errorf("second round changed %v, want %v", gh.changes, want)
	}
	for id, hook := range store.hooks {
		if hook.PayloadURL != service.payloadURL() {
			t.Errorf("the record of %d still says %s", id, hook.PayloadURL)
		}
	}
}

func TestMoveWebhooksUsesASubscriberGitHubLets(t *testing.T) {
	here := branchyAt(t, webhookSecret)
	gh := newFakeGitHub(t)
	gh.hooks["acme/one"] = []fakeHook{{ID: 1, URL: oldAddress}}
	gh.stranger = "token-100"
	store := newFakeStore(t, db.RepoHook{GitHubRepoID: 10, RepoFullName: "acme/one", HookID: 1, PayloadURL: oldAddress})
	store.users = []int64{100, 200}
	service := moveService(here, gh, store)

	if left, err := service.moveWebhooks(context.Background()); err != nil || left != 0 {
		t.Fatalf("left = %d, err = %v", left, err)
	}
	if gh.hooks["acme/one"][0].URL != service.payloadURL() {
		t.Error("the second subscriber was not asked")
	}

	store.hooks[10] = db.RepoHook{GitHubRepoID: 10, RepoFullName: "acme/one", HookID: 1, PayloadURL: oldAddress}
	store.users = nil
	if left, _ := service.moveWebhooks(context.Background()); left != 1 {
		t.Errorf("with nobody connected: left = %d, want 1", left)
	}
}

func TestMoveWebhooksMakesNone(t *testing.T) {
	here := branchyAt(t, webhookSecret)
	gh := newFakeGitHub(t)
	// Ours was removed by hand on GitHub, and in the other repository somebody
	// pointed it at a service of their own.
	gh.hooks["acme/one"] = []fakeHook{{ID: 90, URL: "https://ci.test/hook"}}
	gh.hooks["acme/two"] = []fakeHook{{ID: 2, URL: "https://ci.test/hook"}}
	store := newFakeStore(t,
		db.RepoHook{GitHubRepoID: 10, RepoFullName: "acme/one", HookID: 1, PayloadURL: oldAddress},
		db.RepoHook{GitHubRepoID: 20, RepoFullName: "acme/two", HookID: 2, PayloadURL: oldAddress})

	left, err := moveService(here, gh, store).moveWebhooks(context.Background())
	if err != nil || left != 0 {
		t.Fatalf("left = %d, err = %v, want nothing to try again", left, err)
	}
	if len(gh.changes) != 0 {
		t.Errorf("changed %v, want nothing", gh.changes)
	}
}

func TestMoveWebhooksWaitsForTheAddress(t *testing.T) {
	moved := branchyAt(t, webhookSecret)
	for name, address := range map[string]string{
		"another secret":    branchyAt(t, "another"),
		"a redirect":        serverAt(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, moved+r.URL.Path, 308) }),
		"yes to everything": serverAt(t, func(http.ResponseWriter, *http.Request) {}),
		"nobody there":      "http://127.0.0.1:1",
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.hooks["acme/one"] = []fakeHook{{ID: 1, URL: oldAddress}}
			store := newFakeStore(t, db.RepoHook{GitHubRepoID: 10, RepoFullName: "acme/one", HookID: 1, PayloadURL: oldAddress})
			left, err := moveService(address, gh, store).moveWebhooks(context.Background())
			if err == nil || left != 1 {
				t.Fatalf("left = %d, err = %v, want it to wait", left, err)
			}
			if gh.asked {
				t.Error("GitHub was asked before the address was ready")
			}
			if strings.Contains(err.Error(), webhookSecret) || strings.Contains(err.Error(), "sha256=") {
				t.Errorf("the error carries the secret or a signature: %v", err)
			}
		})
	}
}

func TestMoveWebhooksAsksNobodyWhenAllAreHere(t *testing.T) {
	gh := newFakeGitHub(t)
	address := serverAt(t, func(http.ResponseWriter, *http.Request) { t.Error("the address was asked") })
	store := newFakeStore(t, db.RepoHook{GitHubRepoID: 10, RepoFullName: "acme/one", HookID: 1, PayloadURL: address + "/webhooks/github"})
	if left, err := moveService(address, gh, store).moveWebhooks(context.Background()); err != nil || left != 0 || gh.asked {
		t.Fatalf("left = %d, err = %v, GitHub asked = %t", left, err, gh.asked)
	}
}

// A subscription may be changed before the webhook of its repository was moved.
func TestEnsureWebhookKnowsTheOneAtTheOldAddress(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.hooks["acme/one"] = []fakeHook{{ID: 1, URL: oldAddress, Events: []string{"push"}, Active: true}}
	store := newFakeStore(t, db.RepoHook{GitHubRepoID: 10, RepoFullName: "acme/one", HookID: 1, PayloadURL: oldAddress})
	store.events = []string{"release", "push"}
	service := moveService("https://new.test", gh, store)

	if err := service.EnsureWebhook(context.Background(), 100, 10, "acme/one"); err != nil {
		t.Fatal(err)
	}
	gh.wants(t, "acme/one", fakeHook{ID: 1, URL: service.payloadURL(), Secret: webhookSecret, Events: []string{"push", "release"}, Active: true})

	// The last subscription goes, and nothing of ours stays at any address.
	gh.hooks["acme/one"][0].URL = oldAddress
	store.events = nil
	if err := service.EnsureWebhook(context.Background(), 100, 10, "acme/one"); err != nil {
		t.Fatal(err)
	}
	gh.wants(t, "acme/one")
	if len(store.hooks) != 0 {
		t.Errorf("records left: %v", store.hooks)
	}
}

func moveService(address string, gh *fakeGitHub, store *fakeStore) *Service {
	return NewService(Config{PublicBaseURL: address, GitHubWebhookSecret: webhookSecret}, store,
		github.NewClient(github.Config{APIURL: gh.url}), store.sealer)
}

func serverAt(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

// branchyAt serves the webhook route as Branchy does. A ping touches no store.
func branchyAt(t *testing.T, secret string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("POST /webhooks/github", webhooks.NewHandler(secret, nil, 0, webhooks.Limits{}))
	return serverAt(t, mux.ServeHTTP)
}

type fakeStore struct {
	failingStore
	sealer *oauth.TokenSealer
	hooks  map[int64]db.RepoHook
	users  []int64
	events []string
}

func newFakeStore(t *testing.T, hooks ...db.RepoHook) *fakeStore {
	t.Helper()
	store := &fakeStore{sealer: oauth.NewTokenSealer(strings.Repeat("s", 32)), hooks: map[int64]db.RepoHook{}, users: []int64{100}}
	for _, hook := range hooks {
		store.hooks[hook.GitHubRepoID] = hook
	}
	return store
}

func (s *fakeStore) GetGitHubConnection(_ context.Context, user int64) (db.GitHubConnection, error) {
	sealed, err := s.sealer.Encrypt(fmt.Sprintf("token-%d", user))
	return db.GitHubConnection{TelegramUserID: user, EncryptedAccessToken: sealed}, err
}

func (s *fakeStore) ListActiveEventsForRepo(context.Context, int64) ([]string, error) {
	return s.events, nil
}

func (s *fakeStore) ListConnectedSubscribers(context.Context, int64) ([]int64, error) {
	return s.users, nil
}

func (s *fakeStore) GetRepoHook(_ context.Context, repoID int64) (db.RepoHook, error) {
	hook, ok := s.hooks[repoID]
	if !ok {
		return db.RepoHook{}, db.ErrNotFound
	}
	return hook, nil
}

func (s *fakeStore) ListRepoHooksElsewhere(_ context.Context, payloadURL string) ([]db.RepoHook, error) {
	var out []db.RepoHook
	for _, hook := range s.hooks {
		if hook.PayloadURL != payloadURL {
			out = append(out, hook)
		}
	}
	return out, nil
}

func (s *fakeStore) UpsertRepoHook(_ context.Context, repoID int64, fullName string, hookID int64, events []string, payloadURL string) error {
	s.hooks[repoID] = db.RepoHook{GitHubRepoID: repoID, RepoFullName: fullName, HookID: hookID, Events: events, PayloadURL: payloadURL}
	return nil
}

func (s *fakeStore) DeleteRepoHook(_ context.Context, repoID int64) error {
	delete(s.hooks, repoID)
	return nil
}

type fakeHook struct {
	ID          int64
	URL, Secret string
	Events      []string
	Active      bool
}

// fakeGitHub keeps the webhooks of repositories as GitHub does.
type fakeGitHub struct {
	url   string
	hooks map[string][]fakeHook
	// broken answers every change in a repository with this status.
	broken map[string]int
	// stranger is a token that sees no repository.
	stranger string
	changes  []string
	asked    bool
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	gh := &fakeGitHub{hooks: map[string][]fakeHook{}, broken: map[string]int{}}
	gh.url = serverAt(t, gh.serve)
	return gh
}

func (g *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.asked = true
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // repos OWNER NAME hooks [ID [config]]
	repo := parts[1] + "/" + parts[2]
	if r.Header.Get("Authorization") == "Bearer "+g.stranger {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	type config struct {
		URL    string `json:"url"`
		Secret string `json:"secret,omitempty"`
	}
	type hook struct {
		ID     int64    `json:"id"`
		Events []string `json:"events"`
		Active bool     `json:"active"`
		Config config   `json:"config"`
	}
	if r.Method == http.MethodGet {
		list := []hook{}
		for _, h := range g.hooks[repo] {
			list = append(list, hook{h.ID, h.Events, h.Active, config{URL: h.URL}})
		}
		_ = json.NewEncoder(w).Encode(list)
		return
	}
	if status := g.broken[repo]; status != 0 {
		http.Error(w, `{"message":"broken"}`, status)
		return
	}
	g.changes = append(g.changes, r.Method+" "+r.URL.Path)
	if r.Method == http.MethodPost {
		http.Error(w, `{"message":"no webhook is to be made here"}`, http.StatusTeapot)
		return
	}
	at := slices.IndexFunc(g.hooks[repo], func(h fakeHook) bool { return fmt.Sprint(h.ID) == parts[4] })
	if at < 0 {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	h := &g.hooks[repo][at]
	switch {
	case r.Method == http.MethodDelete:
		g.hooks[repo] = slices.Delete(g.hooks[repo], at, at+1)
		w.WriteHeader(http.StatusNoContent)
		return
	case len(parts) == 6:
		var in config
		_ = json.NewDecoder(r.Body).Decode(&in)
		h.URL, h.Secret = in.URL, in.Secret
	default:
		var in hook
		_ = json.NewDecoder(r.Body).Decode(&in)
		h.URL, h.Secret, h.Events, h.Active = in.Config.URL, in.Config.Secret, in.Events, in.Active
	}
	_ = json.NewEncoder(w).Encode(hook{ID: h.ID, Events: h.Events, Active: h.Active, Config: config{URL: h.URL}})
}

func (g *fakeGitHub) wants(t *testing.T, repo string, want ...fakeHook) {
	t.Helper()
	if got := g.hooks[repo]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the webhooks of %s are\n%+v, want\n%+v", repo, got, want)
	}
}
