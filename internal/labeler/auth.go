package labeler

import (
	"context"
	"net/http"
	"time"

	"golang.org/x/oauth2"
)

func newTokenClient(ctx context.Context, ts oauth2.TokenSource) *http.Client {
	hc := oauth2.NewClient(ctx, ts)
	hc.Timeout = 60 * time.Second
	return hc
}
