package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func Test88vedPlayer(t *testing.T) {
	base, _ := url.Parse("https://www.88ved.com/juqing/8530/1-1.html")
	for _, tc := range []struct{ name, page, want string }{
		{"escaped", `<script>var cms_player = {"url":"https:\/\/cdn.example\/play\/index.m3u8?token=a%2Bb","next_url":"https://other.example/next.m3u8"};</script>`, "https://cdn.example/play/index.m3u8?token=a%2Bb"},
		{"relative", `<script>const cms_player={"url":"/media/index.m3u8"};</script>`, "https://www.88ved.com/media/index.m3u8"},
		{"quoted brace", `<script>var cms_player={"title":"a } b", "url":"//cdn.example/index.m3u8"};</script>`, "https://cdn.example/index.m3u8"},
		{"invalid", `<script>var cms_player={url:'https://cdn.example/index.m3u8'}</script>`, ""},
		{"scheme", `<script>var cms_player={"url":"file:///index.m3u8"}</script>`, ""},
		{"not media", `<script>var cms_player={"url":"https://cdn.example/player?url=index.m3u8"}</script>`, ""},
		{"outside script", `<p>var cms_player={"url":"https://cdn.example/index.m3u8"}</p>`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parse88vedPlayer(strings.NewReader(tc.page), base)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
	for _, host := range []string{"88ved.com", "www.88ved.com", "88ved.com.evil.example", "other.example"} {
		want := host == "88ved.com" || host == "www.88ved.com"
		if is88vedPage("https://"+host+"/page") != want {
			t.Fatal(host)
		}
	}
}

func Test88vedFetchHeadersRedirectAndCancel(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Page") != "configured" {
			t.Error("missing page header")
		}
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final/page", 302)
			return
		}
		fmt.Fprint(w, `<script>var cms_player={"url":"index.m3u8"};</script>`)
	}))
	defer s.Close()
	client := profileClient(s.URL, []HeaderRule{{Name: "X-Page", Value: "configured"}})
	defer client.CloseIdleConnections()
	got, err := fetch88vedPlayer(context.Background(), s.URL+"/start", client)
	if err != nil || got != s.URL+"/final/index.m3u8" {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = fetch88vedPlayer(ctx, s.URL, client); err == nil {
		t.Fatal("cancel ignored")
	}
	a := &WebApp{dependencyCheck: func() map[string]bool { return map[string]bool{"ffmpeg": true} }}
	if err = a.checkDependencies(Resolved{URL: "https://www.88ved.com/juqing/8530/1-1.html", Mode: "page"}); err != nil {
		t.Fatal(err)
	}
	if err = a.checkDependencies(Resolved{URL: "https://other.example/page", Mode: "page"}); err == nil {
		t.Fatal("other sites require chrome")
	}
}

// Opt-in network smoke test: fetch the real page, playlist, key and first segment.
func Test88vedLive(t *testing.T) {
	if os.Getenv("M3U8_TEST_88VED") != "1" {
		t.Skip("set M3U8_TEST_88VED=1 for live verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	urls, err := discoverContext(ctx, "https://www.88ved.com/juqing/8530/1-1.html", 0, nil, nil)
	if err != nil || len(urls) != 1 {
		t.Fatalf("discovery: %v %v", urls, err)
	}
	client := newDownloadClient(urls[0])
	defer client.CloseIdleConnections()
	client.Transport = &contextTransport{ctx: ctx, base: client.Transport}
	segments, err := parsePlaylist(urls[0], map[string]bool{}, client)
	if err != nil || len(segments) == 0 {
		t.Fatalf("playlist: %d %v", len(segments), err)
	}
	keys := map[string][]byte{}
	var mu sync.Mutex
	data, err := downloadAndDecryptSegment(client, segments[0], &keys, &mu)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 188 || data[0] != 0x47 || (len(data) > 188 && data[188] != 0x47) {
		t.Fatal("decrypted segment is not MPEG-TS")
	}
	t.Logf("parsed %d segments; decrypted first segment: %d bytes", len(segments), len(data))
}

func Test88vedFetchRetriesTransientErrors(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusNotFound} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.WriteHeader(status)
					return
				}
				fmt.Fprint(w, `<script>var cms_player={"url":"/index.m3u8"};</script>`)
			}))
			defer s.Close()
			got, err := fetch88vedPlayer(context.Background(), s.URL, s.Client())
			if status == http.StatusNotFound {
				if err == nil || calls != 1 {
					t.Fatalf("permanent error retried: %d %v", calls, err)
				}
			} else if err != nil || calls != 2 || got != s.URL+"/index.m3u8" {
				t.Fatalf("retry: %q %d %v", got, calls, err)
			}
		})
	}
}

func Test88vedRetryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		cancel()
	}))
	defer s.Close()
	start := time.Now()
	if _, err := fetch88vedPlayer(ctx, s.URL, s.Client()); err == nil || time.Since(start) > time.Second {
		t.Fatal("retry ignored cancellation", err)
	}
}
