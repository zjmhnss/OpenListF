package emby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newTestEmby(server *httptest.Server, rootFolderID string, pageSize int) *Emby {
	return &Emby{
		Addition: Addition{
			RootID:   driver.RootID{RootFolderID: rootFolderID},
			URL:      server.URL,
			ApiKey:   "test-key",
			UserID:   "user-1",
			PageSize: pageSize,
		},
		client: server.Client(),
		token:  "test-key",
		userID: "user-1",
	}
}

func TestConfigDefaultRootEmpty(t *testing.T) {
	if config.DefaultRoot != "" {
		t.Fatalf("expected config.DefaultRoot to be empty, got %q", config.DefaultRoot)
	}
}

func TestListEmptyRootUsesViews(t *testing.T) {
	var calledViews bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "test-key" {
			t.Errorf("expected X-Emby-Token header, got %q", r.Header.Get("X-Emby-Token"))
		}
		switch r.URL.Path {
		case "/Users/user-1/Views":
			calledViews = true
			writeJSON(w, listResp{
				Items: []embyItem{
					{Name: "热门电影", ID: "view-movies", Type: "CollectionFolder", IsFolder: true},
					{Name: "热门华语剧", ID: "view-tv", Type: "CollectionFolder", IsFolder: true},
				},
				TotalRecordCount: 2,
			})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := newTestEmby(srv, "", 0)
	objs, err := d.List(context.Background(), &model.Object{Path: "/"}, model.ListArgs{})
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if !calledViews {
		t.Fatalf("expected /Users/user-1/Views to be called")
	}
	if len(objs) != 2 {
		t.Fatalf("expected 2 views, got %d", len(objs))
	}
	if objs[0].GetName() != "热门电影 (IDview-movies)" || !objs[0].IsDir() {
		t.Fatalf("unexpected first view: name=%q isDir=%v", objs[0].GetName(), objs[0].IsDir())
	}
}

func TestListLegacyRoot1Fallback(t *testing.T) {
	t.Run("empty ParentId=1 falls back to Views", func(t *testing.T) {
		var itemsCalled, viewsCalled bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/user-1/Items":
				itemsCalled = true
				if r.URL.Query().Get("ParentId") != "1" {
					t.Errorf("expected ParentId=1, got %q", r.URL.Query().Get("ParentId"))
				}
				writeJSON(w, listResp{Items: []embyItem{}, TotalRecordCount: 0})
			case "/Users/user-1/Views":
				viewsCalled = true
				writeJSON(w, listResp{
					Items:            []embyItem{{Name: "Movies", ID: "v1", Type: "CollectionFolder", IsFolder: true}},
					TotalRecordCount: 1,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		d := newTestEmby(srv, "1", 0)
		objs, err := d.List(context.Background(), &model.Object{ID: "1", Path: "/"}, model.ListArgs{})
		if err != nil {
			t.Fatalf("List failed: %v", err)
		}
		if !itemsCalled || !viewsCalled {
			t.Fatalf("expected both Items(ParentId=1) and Views to be called (items=%v, views=%v)", itemsCalled, viewsCalled)
		}
		if len(objs) != 1 || objs[0].GetID() != "v1" {
			t.Fatalf("unexpected objs: %+v", objs)
		}
	})

	t.Run("non-empty ParentId=1 returns items directly", func(t *testing.T) {
		var viewsCalled bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/user-1/Items":
				writeJSON(w, listResp{
					Items:            []embyItem{{Name: "RootLib", ID: "r1", Type: "CollectionFolder", IsFolder: true}},
					TotalRecordCount: 1,
				})
			case "/Users/user-1/Views":
				viewsCalled = true
				writeJSON(w, listResp{TotalRecordCount: 0})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		d := newTestEmby(srv, "1", 0)
		objs, err := d.List(context.Background(), &model.Object{ID: "1", Path: "/"}, model.ListArgs{})
		if err != nil {
			t.Fatalf("List failed: %v", err)
		}
		if viewsCalled {
			t.Fatalf("did not expect Views fallback when ParentId=1 is non-empty")
		}
		if len(objs) != 1 || objs[0].GetID() != "r1" {
			t.Fatalf("unexpected objs: %+v", objs)
		}
	})
}

func TestListPaginationWithinPageSize(t *testing.T) {
	all := []embyItem{
		{Name: "M1", ID: "1", Type: "Movie", Path: "/M1/M1.mkv"},
		{Name: "M2", ID: "2", Type: "Movie", Path: "/M2/M2.mkv"},
		{Name: "M3", ID: "3", Type: "Movie", Path: "/M3/M3.mkv"},
		{Name: "M4", ID: "4", Type: "Movie", Path: "/M4/M4.mkv"},
		{Name: "M5", ID: "5", Type: "Movie", Path: "/M5/M5.mkv"},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users/user-1/Items" {
			http.NotFound(w, r)
			return
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("StartIndex"))
		end := start + 2
		if end > len(all) {
			end = len(all)
		}
		if start >= len(all) {
			writeJSON(w, listResp{Items: nil, TotalRecordCount: len(all)})
			return
		}
		writeJSON(w, listResp{Items: all[start:end], TotalRecordCount: len(all)})
	}))
	defer srv.Close()

	d := newTestEmby(srv, "lib-1", 10)
	objs, err := d.List(context.Background(), &model.Object{ID: "lib-1", Path: "/"}, model.ListArgs{})
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(objs) != 5 {
		t.Fatalf("expected 5 items, got %d", len(objs))
	}
	for i, obj := range objs {
		wantID := strconv.Itoa(i + 1)
		if obj.GetID() != wantID {
			t.Fatalf("index %d: want id %s, got %s", i, wantID, obj.GetID())
		}
	}
}

func TestListVirtualPagesForLargeLibrary(t *testing.T) {
	all := make([]embyItem, 12)
	for i := range all {
		id := strconv.Itoa(i + 1)
		all[i] = embyItem{
			Name: fmt.Sprintf("Movie%d", i+1),
			ID:   id,
			Type: "Movie",
			Path: fmt.Sprintf("/Movie%d/Movie%d.mkv", i+1, i+1),
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users/user-1/Items" {
			http.NotFound(w, r)
			return
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("StartIndex"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("Limit"))
		if limit <= 0 || limit > 2 {
			limit = 2 // server cap at 2/page
		}
		end := start + limit
		if end > len(all) {
			end = len(all)
		}
		if start >= len(all) {
			writeJSON(w, listResp{Items: nil, TotalRecordCount: len(all)})
			return
		}
		writeJSON(w, listResp{Items: all[start:end], TotalRecordCount: len(all)})
	}))
	defer srv.Close()

	d := newTestEmby(srv, "big-lib", 5)
	pages, err := d.List(context.Background(), &model.Object{ID: "big-lib", Path: "/"}, model.ListArgs{})
	if err != nil {
		t.Fatalf("List virtual pages failed: %v", err)
	}
	if len(pages) != 3 {
		t.Fatalf("expected 3 virtual page folders, got %d", len(pages))
	}
	if pages[0].GetName() != "Page 01 (1-5)" || pages[1].GetName() != "Page 02 (6-10)" || pages[2].GetName() != "Page 03 (11-12)" {
		t.Fatalf("unexpected page names: %q, %q, %q", pages[0].GetName(), pages[1].GetName(), pages[2].GetName())
	}

	page2Items, err := d.List(context.Background(), pages[1], model.ListArgs{})
	if err != nil {
		t.Fatalf("List page 2 failed: %v", err)
	}
	if len(page2Items) != 5 {
		t.Fatalf("expected 5 items on page 2, got %d", len(page2Items))
	}
	if page2Items[0].GetID() != "6" || page2Items[4].GetID() != "10" {
		t.Fatalf("unexpected page 2 item range: first=%s last=%s", page2Items[0].GetID(), page2Items[4].GetID())
	}
}

func TestCollectPageItemsStopsWhenServerIgnoresStartIndex(t *testing.T) {
	calls := 0
	first := &listResp{
		Items:            []embyItem{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}},
		TotalRecordCount: 100,
	}
	items, err := collectPageItems(first, 0, 10, func(start, lim int) (*listResp, error) {
		calls++
		return &listResp{
			Items:            []embyItem{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}},
			TotalRecordCount: 100,
		}, nil
	})
	if err != nil {
		t.Fatalf("collectPageItems failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected pagination to stop after 1 duplicate round, got %d", calls)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 unique items, got %d", len(items))
	}
}

func TestSeriesSeasonEpisodeBrowsing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Shows/series-1/Seasons":
			if r.URL.Query().Get("UserId") != "user-1" {
				t.Errorf("expected UserId=user-1, got %q", r.URL.Query().Get("UserId"))
			}
			writeJSON(w, listResp{
				Items:            []embyItem{{Name: "第 1 季", ID: "season-1", Type: "Season", IsFolder: true}},
				TotalRecordCount: 1,
			})
		case "/Shows/series-1/Episodes":
			if r.URL.Query().Get("SeasonId") != "season-1" {
				t.Errorf("expected SeasonId=season-1, got %q", r.URL.Query().Get("SeasonId"))
			}
			writeJSON(w, listResp{
				Items: []embyItem{
					{
						Name:        "第一集",
						ID:          "ep-1",
						Type:        "Episode",
						MediaType:   "Video",
						Path:        "/剧/剧.S01E01.(mp4).strm",
						Container:   "mkv",
						SeriesName:  "测试剧",
						IndexNumber: 1,
						ParentIndex: 1,
						MediaSources: []embyMediaSource{
							{ID: "ms-1", Path: "/剧/剧.S01E01.mp4", Container: "mp4", Size: 12345},
						},
					},
					{
						Name:        "第二集",
						ID:          "ep-2",
						Type:        "Episode",
						MediaType:   "Video",
						Path:        "/剧/剧.S01E02.strm",
						Container:   "strm",
						SeriesName:  "测试剧",
						IndexNumber: 2,
						ParentIndex: 1,
						MediaSources: []embyMediaSource{
							{ID: "ms-2", Path: "/剧/剧.S01E02.mkv", Container: "mkv,webm", Size: 67890},
						},
					},
				},
				TotalRecordCount: 2,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := newTestEmby(srv, "", 500)
	seriesObj := &embyObj{
		Object:   model.Object{ID: "series-1", Name: "测试剧 (IDseries-1)", Path: "/测试剧 (IDseries-1)", IsFolder: true},
		ItemType: "Series",
	}
	seasons, err := d.List(context.Background(), seriesObj, model.ListArgs{})
	if err != nil {
		t.Fatalf("list series failed: %v", err)
	}
	if len(seasons) != 1 || seasons[0].GetID() != "season-1" {
		t.Fatalf("unexpected seasons: %+v", seasons)
	}

	eps, err := d.List(context.Background(), seasons[0], model.ListArgs{})
	if err != nil {
		t.Fatalf("list season episodes failed: %v", err)
	}
	if len(eps) != 2 {
		t.Fatalf("expected 2 episodes, got %d", len(eps))
	}
	if !strings.HasSuffix(eps[0].GetName(), ".mp4") {
		t.Fatalf("expected ep-1 to have .mp4 ext, got %q", eps[0].GetName())
	}
	if eps[0].GetSize() != 12345 {
		t.Fatalf("expected ep-1 size 12345 from MediaSources, got %d", eps[0].GetSize())
	}
	if !strings.HasSuffix(eps[1].GetName(), ".mkv") {
		t.Fatalf("expected ep-2 to have .mkv ext, got %q", eps[1].GetName())
	}
	if strings.HasSuffix(eps[0].GetName(), ".strm") || strings.HasSuffix(eps[1].GetName(), ".strm") {
		t.Fatalf("episodes must not use .strm extension")
	}
}

func TestSeriesFallbackAndVideoExtFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Shows/series-2/Seasons":
			http.Error(w, "not supported", http.StatusNotFound)
		case "/Users/user-1/Items":
			writeJSON(w, listResp{
				Items: []embyItem{
					{
						Name:        "Episode One",
						ID:          "ep-99",
						Type:        "Episode",
						MediaType:   "Video",
						Path:        "",
						Container:   "strm",
						SeriesName:  "Show Two",
						IndexNumber: 1,
						ParentIndex: 1,
					},
				},
				TotalRecordCount: 1,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := newTestEmby(srv, "", 500)
	seriesObj := &embyObj{
		Object:   model.Object{ID: "series-2", Name: "Show Two", Path: "/Show Two", IsFolder: true},
		ItemType: "Series",
	}
	eps, err := d.List(context.Background(), seriesObj, model.ListArgs{})
	if err != nil {
		t.Fatalf("list series fallback failed: %v", err)
	}
	if len(eps) != 1 {
		t.Fatalf("expected 1 episode, got %d", len(eps))
	}
	if !strings.HasSuffix(eps[0].GetName(), ".mkv") {
		t.Fatalf("expected video episode with strm container and empty path to fall back to .mkv, got %q", eps[0].GetName())
	}
}

func TestLinkNormalizesContainer(t *testing.T) {
	cases := []struct {
		name     string
		ms       embyMediaSource
		wantPath string
	}{
		{
			name:     "ignores strm and uses path extension",
			ms:       embyMediaSource{ID: "ms-1", Container: "strm", Path: "/a/b/video.mp4", SupportsDirectStream: true},
			wantPath: "/Videos/item-1/stream.mp4",
		},
		{
			name:     "uses first comma-separated container",
			ms:       embyMediaSource{ID: "ms-2", Container: "MKV, webm", Path: "/a/b/video.strm", SupportsDirectStream: true},
			wantPath: "/Videos/item-1/stream.mkv",
		},
		{
			name:     "omits ext when both container and path are strm",
			ms:       embyMediaSource{ID: "ms-3", Container: "strm", Path: "/a/b/video.strm", SupportsDirectStream: true},
			wantPath: "/Videos/item-1/stream",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Emby-Token") != "test-key" {
					t.Errorf("expected X-Emby-Token header on Link detail request")
				}
				writeJSON(w, itemDetailResp{MediaSources: []embyMediaSource{tc.ms}})
			}))
			defer srv.Close()

			d := newTestEmby(srv, "", 500)
			lnk, err := d.Link(context.Background(), &model.Object{ID: "item-1", Name: "video"}, model.LinkArgs{})
			if err != nil {
				t.Fatalf("Link failed: %v", err)
			}
			if !strings.Contains(lnk.URL, tc.wantPath+"?") {
				t.Fatalf("expected URL containing %q, got %q", tc.wantPath+"?", lnk.URL)
			}
		})
	}
}

func TestInternalAPIsUseHeaderOnlyAuth(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		if r.Header.Get("X-Emby-Token") != "test-key" {
			t.Errorf("%s: missing X-Emby-Token header", r.URL.Path)
		}
		if r.URL.Query().Has("api_key") || strings.Contains(r.URL.RawQuery, "test-key") {
			t.Errorf("%s: unexpected secret in query %q", r.URL.Path, r.URL.RawQuery)
		}
		switch r.URL.Path {
		case "/Users/user-1/Views", "/Users/user-1/Items", "/Shows/s1/Seasons", "/Shows/s1/Episodes":
			writeJSON(w, listResp{Items: nil, TotalRecordCount: 0})
		case "/Users/user-1/Items/m1":
			writeJSON(w, itemDetailResp{})
		case "/Videos/m1/stream":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := newTestEmby(srv, "", 500)
	if _, err := d.getViews(context.Background()); err != nil {
		t.Fatalf("getViews failed: %v", err)
	}
	if _, err := d.getItemsPage(context.Background(), "p1", 0, 10); err != nil {
		t.Fatalf("getItemsPage failed: %v", err)
	}
	if _, err := d.getSeasons(context.Background(), "s1"); err != nil {
		t.Fatalf("getSeasons failed: %v", err)
	}
	if _, err := d.getEpisodesPage(context.Background(), "s1", "sea1", 0, 10); err != nil {
		t.Fatalf("getEpisodesPage failed: %v", err)
	}
	if _, err := d.Link(context.Background(), &model.Object{ID: "m1", Name: "movie"}, model.LinkArgs{}); err != nil {
		t.Fatalf("Link failed: %v", err)
	}
	if len(seen) < 5 {
		t.Fatalf("expected all 5 endpoints to be called, got %v", seen)
	}
}

func TestSecretRedactionAndErrorBodyLimit(t *testing.T) {
	t.Run("doGetJSON redacts token and caps error body at 4096 bytes", func(t *testing.T) {
		longBody := "prefix secret-tok-123 " + strings.Repeat("A", 6000) + " tail-marker"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, longBody, http.StatusInternalServerError)
		}))
		defer srv.Close()

		d := newTestEmby(srv, "", 500)
		d.token = "secret-tok-123"
		var out listResp
		err := d.doGetJSON(context.Background(), srv.URL+"/fail?api_key=secret-tok-123", &out)
		if err == nil {
			t.Fatalf("expected error")
		}
		msg := err.Error()
		if strings.Contains(msg, "secret-tok-123") {
			t.Fatalf("error leaked token: %s", msg)
		}
		if strings.Contains(msg, "tail-marker") {
			t.Fatalf("expected error body to be capped at %d bytes", maxErrorBodyBytes)
		}
		if !strings.Contains(msg, "***") {
			t.Fatalf("expected redacted marker *** in error: %s", msg)
		}
	})

	t.Run("doGetJSON sanitizes network url.Error", func(t *testing.T) {
		d := newTestEmby(httptest.NewServer(http.NotFoundHandler()), "", 500)
		d.token = "tok+special=1"
		d.client = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("dial failed for %s", req.URL.String())
			}),
		}
		var out listResp
		err := d.doGetJSON(context.Background(), "https://example.invalid/Items?api_key=tok%2Bspecial%3D1", &out)
		if err == nil {
			t.Fatalf("expected error")
		}
		msg := err.Error()
		if strings.Contains(msg, "tok+special=1") || strings.Contains(msg, "tok%2Bspecial%3D1") {
			t.Fatalf("network error leaked token: %s", msg)
		}
		if !strings.Contains(msg, "***") {
			t.Fatalf("expected *** in sanitized network error: %s", msg)
		}
	})

	t.Run("login redacts password in error response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "bad creds: my-super-pw", http.StatusUnauthorized)
		}))
		defer srv.Close()

		d := newTestEmby(srv, "", 500)
		d.Username = "alice"
		d.Password = "my-super-pw"
		err := d.login(context.Background())
		if err == nil {
			t.Fatalf("expected login error")
		}
		if strings.Contains(err.Error(), "my-super-pw") {
			t.Fatalf("login error leaked password: %s", err.Error())
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestBuildEmbyURLEscapesSegments(t *testing.T) {
	u, err := buildEmbyURL("https://emby.example.com/sub/", "Users", "../secret", "Items", "a/b c")
	if err != nil {
		t.Fatalf("buildEmbyURL failed: %v", err)
	}
	want := "https://emby.example.com/sub/Users/..%2Fsecret/Items/a%2Fb%20c"
	if u.String() != want {
		t.Fatalf("want %q, got %q", want, u.String())
	}
}

func TestLinkHideApiKeyModes(t *testing.T) {
	cleanTarget := "https://cdn.example.com/file.mkv?X-Amz-Expires=900&sig=abc"

	t.Run("auto resolves HEAD 302 and sets Expiration", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/user-1/Items/item-1":
				writeJSON(w, itemDetailResp{MediaSources: []embyMediaSource{{ID: "ms1", Container: "mkv", SupportsDirectStream: true}}})
			case "/Videos/item-1/stream.mkv":
				if r.Method != http.MethodHead {
					t.Errorf("expected HEAD first, got %s", r.Method)
				}
				if r.Header.Get("X-Emby-Token") != "test-key" {
					t.Errorf("missing X-Emby-Token header")
				}
				if r.URL.Query().Has("api_key") {
					t.Errorf("redirect probe must not send api_key in query")
				}
				w.Header().Set("Location", cleanTarget)
				w.WriteHeader(http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		d := newTestEmby(srv, "", 500) // empty HideApiKey defaults to auto
		lnk, err := d.Link(context.Background(), &model.Object{ID: "item-1", Name: "m.mkv"}, model.LinkArgs{})
		if err != nil {
			t.Fatalf("Link failed: %v", err)
		}
		if lnk.URL != cleanTarget {
			t.Fatalf("want %q, got %q", cleanTarget, lnk.URL)
		}
		if strings.Contains(lnk.URL, "test-key") || strings.Contains(lnk.URL, "api_key") {
			t.Fatalf("resolved URL leaked secret: %q", lnk.URL)
		}
		if lnk.Expiration == nil || *lnk.Expiration < minRedirectLinkTTL || *lnk.Expiration > maxRedirectLinkTTL {
			t.Fatalf("unexpected expiration: %v", lnk.Expiration)
		}
	})

	t.Run("auto falls back from HEAD 405 to GET Range bytes=0-0", func(t *testing.T) {
		var gotRange string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/user-1/Items/item-1":
				writeJSON(w, itemDetailResp{MediaSources: []embyMediaSource{{ID: "ms1", Container: "mp4", SupportsDirectStream: true}}})
			case "/Videos/item-1/stream.mp4":
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				gotRange = r.Header.Get("Range")
				w.Header().Set("Location", cleanTarget)
				w.WriteHeader(http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		d := newTestEmby(srv, "", 500)
		d.HideApiKey = "auto"
		lnk, err := d.Link(context.Background(), &model.Object{ID: "item-1", Name: "m.mp4"}, model.LinkArgs{})
		if err != nil {
			t.Fatalf("Link failed: %v", err)
		}
		if gotRange != "bytes=0-0" {
			t.Fatalf("expected GET fallback Range bytes=0-0, got %q", gotRange)
		}
		if lnk.URL != cleanTarget {
			t.Fatalf("want %q, got %q", cleanTarget, lnk.URL)
		}
	})

	t.Run("auto falls back to query api_key when upstream streams 200 directly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/user-1/Items/item-1":
				writeJSON(w, itemDetailResp{MediaSources: []embyMediaSource{{ID: "ms1", Container: "mkv", SupportsDirectStream: true}}})
			case "/Videos/item-1/stream.mkv":
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		d := newTestEmby(srv, "", 500)
		d.HideApiKey = "auto"
		lnk, err := d.Link(context.Background(), &model.Object{ID: "item-1", Name: "m.mkv"}, model.LinkArgs{})
		if err != nil {
			t.Fatalf("Link failed: %v", err)
		}
		if !strings.Contains(lnk.URL, "api_key=test-key") {
			t.Fatalf("expected auto fallback to query api_key on 200, got %q", lnk.URL)
		}
	})

	t.Run("strict never exposes api_key on 200 or leaking 302", func(t *testing.T) {
		for _, mode := range []string{"direct-200", "leaking-302"} {
			t.Run(mode, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/Users/user-1/Items/item-1":
						writeJSON(w, itemDetailResp{MediaSources: []embyMediaSource{{ID: "ms1", Container: "mkv", SupportsDirectStream: true}}})
					case "/Videos/item-1/stream.mkv":
						if mode == "leaking-302" {
							w.Header().Set("Location", "https://upstream.example.com/file?api_key=test-key")
							w.WriteHeader(http.StatusFound)
							return
						}
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				d := newTestEmby(srv, "", 500)
				d.HideApiKey = "strict"
				lnk, err := d.Link(context.Background(), &model.Object{ID: "item-1", Name: "m.mkv"}, model.LinkArgs{})
				if err != nil {
					t.Fatalf("Link failed: %v", err)
				}
				if strings.Contains(lnk.URL, "api_key") || strings.Contains(lnk.URL, "test-key") {
					t.Fatalf("strict mode leaked secret in URL: %q", lnk.URL)
				}
				if lnk.Header.Get("X-Emby-Token") != "test-key" {
					t.Fatalf("expected X-Emby-Token header in strict fallback, got %v", lnk.Header)
				}
			})
		}
	})

	t.Run("off skips redirect probe and returns query api_key", func(t *testing.T) {
		probed := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/user-1/Items/item-1":
				writeJSON(w, itemDetailResp{MediaSources: []embyMediaSource{{ID: "ms1", Container: "mkv", SupportsDirectStream: true}}})
			case "/Videos/item-1/stream.mkv":
				probed = true
				w.Header().Set("Location", cleanTarget)
				w.WriteHeader(http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		d := newTestEmby(srv, "", 500)
		d.HideApiKey = "off"
		lnk, err := d.Link(context.Background(), &model.Object{ID: "item-1", Name: "m.mkv"}, model.LinkArgs{})
		if err != nil {
			t.Fatalf("Link failed: %v", err)
		}
		if probed {
			t.Fatalf("expected off mode to skip redirect probe")
		}
		if !strings.Contains(lnk.URL, "api_key=test-key") {
			t.Fatalf("expected off mode to include api_key, got %q", lnk.URL)
		}
	})
}
