// SPDX-License-Identifier: Apache-2.0
package subscriptions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"branchy/internal/db"
	"branchy/internal/github"
	"branchy/internal/webhooks"
)

const (
	// moveAfter is the wait before the first webhook is moved. A deploy that
	// does not get healthy in ninety seconds is rolled back to the version
	// before, and the webhooks should then still be where that one left them.
	moveAfter = 2 * time.Minute
	// moveRetry is the wait after a round that left webhooks behind. It doubles
	// up to moveRetryMax.
	moveRetry    = time.Minute
	moveRetryMax = time.Hour
)

// errNoWebhook: GitHub listed the webhooks of the repository and none is ours.
var errNoWebhook = errors.New("the repository has no webhook of Branchy")

// MoveWebhooks gives the address of today to every repository webhook that was
// registered at another one, before PUBLIC_BASE_URL changed, and returns when
// none is left. Most starts find nothing to move and ask nobody anything.
//
// The old address has to answer until this is done: GitHub follows no redirect
// and does not repeat a delivery that failed.
func (s *Service) MoveWebhooks(ctx context.Context) {
	wait, retry := moveAfter, moveRetry
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		left, err := s.moveWebhooks(ctx)
		if ctx.Err() != nil || err == nil && left == 0 {
			return
		}
		wait, retry = retry, min(2*retry, moveRetryMax)
		slog.Warn("repo webhooks wait for their new address", "left", left, "error", err, "retry_in", wait)
	}
}

// moveWebhooks is one round: how many webhooks could not be moved and are worth
// another try, or why none was tried.
func (s *Service) moveWebhooks(ctx context.Context) (int, error) {
	hooks, err := s.store.ListRepoHooksElsewhere(ctx, s.payloadURL())
	if err != nil || len(hooks) == 0 {
		return 0, err
	}
	if err := s.checkAddress(ctx); err != nil {
		return len(hooks), fmt.Errorf("%s is not ready for GitHub: %w", s.payloadURL(), err)
	}
	left := 0
	for _, hook := range hooks {
		switch err := s.moveWebhook(ctx, hook.GitHubRepoID); {
		case err == nil:
			slog.Info("repo webhook moved", "repo", hook.RepoFullName, "hook_id", hook.HookID)
		case errors.Is(err, errNoWebhook):
			// Removed on GitHub by hand. The next change of a subscription
			// registers one, as it always has.
			slog.Warn("repo webhook not moved", "repo", hook.RepoFullName, "hook_id", hook.HookID, "error", err)
		default:
			left++
			slog.Warn("repo webhook not moved", "repo", hook.RepoFullName, "hook_id", hook.HookID, "error", err)
		}
	}
	return left, nil
}

// moveWebhook moves the webhook of one repository, with the token of whichever
// subscriber GitHub lets do it. It never makes one.
func (s *Service) moveWebhook(ctx context.Context, repoID int64) error {
	mu := s.repoMutex(repoID)
	mu.Lock()
	defer mu.Unlock()

	// Read again under the lock: a change of a subscription may have moved it.
	hook, err := s.store.GetRepoHook(ctx, repoID)
	if errors.Is(err, db.ErrNotFound) || err == nil && hook.PayloadURL == s.payloadURL() {
		return nil
	}
	if err != nil {
		return err
	}
	users, err := s.store.ListConnectedSubscribers(ctx, repoID)
	if err != nil {
		return err
	}
	err = errors.New("no subscriber is connected to GitHub")
	for _, user := range users {
		if err = s.moveWebhookAs(ctx, user, hook); err == nil || errors.Is(err, errNoWebhook) {
			break
		}
	}
	return err
}

func (s *Service) moveWebhookAs(ctx context.Context, telegramUserID int64, hook db.RepoHook) error {
	token, err := s.accessToken(ctx, telegramUserID)
	if err != nil {
		return err
	}
	payloadURL := s.payloadURL()
	found, ok, err := s.github.FindWebhook(ctx, token, hook.RepoFullName, payloadURL, github.KnownHook{ID: hook.HookID, URL: hook.PayloadURL})
	if err != nil {
		return err
	}
	if !ok {
		return errNoWebhook
	}
	// It is there already when it was moved by hand, or when the record of the
	// last move was not written.
	if found.Config.URL != payloadURL {
		if err := s.github.MoveWebhook(ctx, token, hook.RepoFullName, found.ID, payloadURL, s.cfg.GitHubWebhookSecret); err != nil {
			return err
		}
	}
	return s.store.UpsertRepoHook(ctx, hook.GitHubRepoID, hook.RepoFullName, found.ID, hook.Events, payloadURL)
}

// checkAddress asks the address of today the way GitHub will. Only a Branchy
// with this webhook secret takes a signed ping and refuses an unsigned one: a
// name without a tunnel, a redirect and a server of somebody else do not.
func (s *Service) checkAddress(ctx context.Context) error {
	body := []byte(`{"zen":"Is this address ours?"}`)
	for _, ask := range []struct {
		signature string
		want      int
	}{
		{"", http.StatusUnauthorized},
		{webhooks.Sign(s.cfg.GitHubWebhookSecret, body), http.StatusOK},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.payloadURL(), bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "branchy")
		req.Header.Set("X-GitHub-Event", "ping")
		req.Header.Set("X-GitHub-Delivery", "address-check")
		if ask.signature != "" {
			req.Header.Set("X-Hub-Signature-256", ask.signature)
		}
		resp, err := addressClient.Do(req)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != ask.want {
			return fmt.Errorf("a ping with signature %t was answered %d, want %d", ask.signature != "", resp.StatusCode, ask.want)
		}
	}
	return nil
}

var addressClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}
