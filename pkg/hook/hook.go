package hook

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"
)

var client = &http.Client{Timeout: 10 * time.Second}

// Fire calls each endpoint with GET query variables repo and branches. Hooks
// are best effort: request failures and non-2xx responses are logged, never
// returned to the push.
func Fire(ctx context.Context, logger *zap.Logger, endpoints []string, repoName string, branches []string) {
	if len(endpoints) == 0 || len(branches) == 0 {
		return
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	ctx = context.WithoutCancel(ctx)

	for _, endpoint := range endpoints {
		u, err := url.Parse(endpoint)
		if err != nil {
			logger.Error("githost hook URL is invalid", zap.String("hook", endpoint), zap.Error(err))
			continue
		}
		q := u.Query()
		q.Set("repo", repoName)
		q.Set("branches", strings.Join(branches, ","))
		u.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			logger.Error("githost hook request could not be built", zap.String("hook", endpoint), zap.Error(err))
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			logger.Error("githost hook request failed", zap.String("hook", endpoint), zap.Error(err))
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			logger.Error("githost hook returned non-2xx", zap.String("hook", endpoint), zap.Int("status", resp.StatusCode))
		}
	}
}
