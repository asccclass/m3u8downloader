package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

func is88vedPage(source string) bool {
	u, err := validURL(source)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host == "88ved.com" || host == "www.88ved.com"
}

var cmsPlayerAssignment = regexp.MustCompile(`\b(?:var|let|const)\s+cms_player\s*=\s*`)

// Decode only the player's JSON data; never execute page or advertising scripts.
func parse88vedPlayer(body io.Reader, base *url.URL) (string, error) {
	z := html.NewTokenizer(body)
	inScript := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return "", z.Err()
			}
			return "", fmt.Errorf("88ved 頁面沒有有效的 cms_player M3U8 網址")
		case html.StartTagToken:
			name, _ := z.TagName()
			inScript = string(name) == "script"
		case html.EndTagToken:
			inScript = false
		case html.TextToken:
			if !inScript {
				continue
			}
			script := string(z.Text())
			loc := cmsPlayerAssignment.FindStringIndex(script)
			if loc == nil {
				continue
			}
			var player struct {
				URL string `json:"url"`
			}
			if json.NewDecoder(strings.NewReader(script[loc[1]:])).Decode(&player) != nil {
				continue
			}
			ref, err := url.Parse(strings.TrimSpace(player.URL))
			if err != nil {
				continue
			}
			target := base.ResolveReference(ref)
			if _, err = validURL(target.String()); err != nil || !strings.HasSuffix(strings.ToLower(target.Path), ".m3u8") {
				continue
			}
			return target.String(), nil
		}
	}
}

func fetch88vedPlayer(ctx context.Context, source string, client *http.Client) (string, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		media, retry, err := fetch88vedPlayerOnce(ctx, source, client)
		if err == nil {
			return media, nil
		}
		last = err
		if !retry || attempt == 2 {
			break
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
	return "", last
}

func fetch88vedPlayerOnce(ctx context.Context, source string, client *http.Client) (string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return "", true, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", retryableResponse(resp), responseStatusError(resp)
	}
	const maxPage = 2 * 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPage+1))
	if err != nil {
		return "", true, err
	}
	if len(body) > maxPage {
		return "", false, fmt.Errorf("88ved 頁面超過大小限制")
	}
	media, err := parse88vedPlayer(strings.NewReader(string(body)), resp.Request.URL)
	return media, false, err
}
