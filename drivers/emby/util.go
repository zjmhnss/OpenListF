package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

const (
	defaultPageSize     = 500
	maxPageSize         = 5000
	maxPaginationRounds = 25
	itemFields          = "Path,Size,DateCreated,SeriesName,IndexNumber,ParentIndexNumber,Container,MediaSources"
)

var episodeCodeRegexp = regexp.MustCompile(`(?i)\bS\d{1,2}E\d{1,2}\b`)

func (d *Emby) effectivePageSize() int {
	if d.PageSize <= 0 {
		return defaultPageSize
	}
	if d.PageSize > maxPageSize {
		return maxPageSize
	}
	return d.PageSize
}

func (d *Emby) httpClient() *http.Client {
	if d.client != nil {
		return d.client
	}
	return base.HttpClient
}

func (d *Emby) doGetJSON(ctx context.Context, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if d.token != "" {
		req.Header.Set("X-Emby-Token", d.token)
	}

	resp, err := d.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("emby request failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	return json.NewDecoder(resp.Body).Decode(out)
}

func (d *Emby) login(ctx context.Context) error {
	payload, err := json.Marshal(authReq{
		Username: d.Username,
		Pw:       d.Password,
	})
	if err != nil {
		return err
	}

	endpoint := d.URL + "/Users/AuthenticateByName"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Emby-Authorization", `MediaBrowser Client="OpenList", Device="OpenList", DeviceId="openlist-emby", Version="1.0.0"`)

	resp, err := d.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("emby auth failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var data authResp
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return err
	}
	if strings.TrimSpace(data.AccessToken) == "" || strings.TrimSpace(data.User.ID) == "" {
		return fmt.Errorf("emby auth response missing access token or user id")
	}

	d.token = data.AccessToken
	d.userID = data.User.ID
	return nil
}

func (d *Emby) getViews(ctx context.Context) (*listResp, error) {
	u, err := url.Parse(d.URL + "/Users/" + d.userID + "/Views")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("api_key", d.token)
	u.RawQuery = q.Encode()

	var data listResp
	if err := d.doGetJSON(ctx, u.String(), &data); err == nil {
		return &data, nil
	}
	return d.getItemsPage(ctx, "", 0, d.effectivePageSize())
}

func (d *Emby) getItemsPage(ctx context.Context, parentID string, startIndex, limit int) (*listResp, error) {
	u, err := url.Parse(d.URL + "/Users/" + d.userID + "/Items")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if pid := strings.TrimSpace(parentID); pid != "" {
		q.Set("ParentId", pid)
	}
	q.Set("Recursive", "false")
	q.Set("Fields", itemFields)
	if limit > 0 {
		q.Set("StartIndex", strconv.Itoa(startIndex))
		q.Set("Limit", strconv.Itoa(limit))
	} else if startIndex > 0 {
		q.Set("StartIndex", strconv.Itoa(startIndex))
	}
	q.Set("api_key", d.token)
	u.RawQuery = q.Encode()

	var data listResp
	if err := d.doGetJSON(ctx, u.String(), &data); err != nil {
		return nil, fmt.Errorf("emby list failed: %w", err)
	}
	return &data, nil
}

func (d *Emby) getSeasons(ctx context.Context, seriesID string) (*listResp, error) {
	u, err := url.Parse(d.URL + "/Shows/" + seriesID + "/Seasons")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("UserId", d.userID)
	q.Set("Fields", "DateCreated,Path")
	q.Set("api_key", d.token)
	u.RawQuery = q.Encode()

	var data listResp
	if err := d.doGetJSON(ctx, u.String(), &data); err != nil {
		return nil, fmt.Errorf("emby seasons failed: %w", err)
	}
	return &data, nil
}

func (d *Emby) getEpisodesPage(ctx context.Context, seriesID, seasonID string, startIndex, limit int) (*listResp, error) {
	u, err := url.Parse(d.URL + "/Shows/" + seriesID + "/Episodes")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("UserId", d.userID)
	if sid := strings.TrimSpace(seasonID); sid != "" {
		q.Set("SeasonId", sid)
	}
	q.Set("Fields", itemFields)
	if limit > 0 {
		q.Set("StartIndex", strconv.Itoa(startIndex))
		q.Set("Limit", strconv.Itoa(limit))
	} else if startIndex > 0 {
		q.Set("StartIndex", strconv.Itoa(startIndex))
	}
	q.Set("api_key", d.token)
	u.RawQuery = q.Encode()

	var data listResp
	if err := d.doGetJSON(ctx, u.String(), &data); err != nil {
		return nil, fmt.Errorf("emby episodes failed: %w", err)
	}
	return &data, nil
}

func collectPageItems(first *listResp, startIndex, limit int, fetchNext func(start, lim int) (*listResp, error)) ([]embyItem, error) {
	if first == nil {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(first.Items))
	collected := make([]embyItem, 0, len(first.Items))
	appendBatch := func(items []embyItem) int {
		added := 0
		for _, it := range items {
			if limit > 0 && len(collected) >= limit {
				break
			}
			id := strings.TrimSpace(it.ID)
			if id != "" {
				if _, exists := seen[id]; exists {
					continue
				}
				seen[id] = struct{}{}
			}
			collected = append(collected, it)
			added++
		}
		return added
	}

	appendBatch(first.Items)
	total := first.TotalRecordCount

	for rounds := 0; (limit <= 0 || len(collected) < limit) && startIndex+len(collected) < total && rounds < maxPaginationRounds; rounds++ {
		nextStart := startIndex + len(collected)
		nextLimit := 0
		if limit > 0 {
			nextLimit = limit - len(collected)
		}
		batch, err := fetchNext(nextStart, nextLimit)
		if err != nil {
			return nil, err
		}
		if batch == nil || len(batch.Items) == 0 {
			break
		}
		if appendBatch(batch.Items) == 0 {
			break
		}
	}
	return collected, nil
}

func isFolderItem(it embyItem) bool {
	if it.IsFolder {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(it.Type)) {
	case "collectionfolder", "series", "season", "folder", "boxset":
		return true
	default:
		return false
	}
}

func normalizeContainer(raw string) string {
	seg := strings.Split(raw, ",")[0]
	seg = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(seg), "."))
	if seg == "" || seg == "strm" {
		return ""
	}
	return seg
}

func extractMediaSourceContainer(ms embyMediaSource) string {
	if c := normalizeContainer(ms.Container); c != "" {
		return c
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(ms.Path)))
	if ext != "" && ext != ".strm" {
		return strings.TrimPrefix(ext, ".")
	}
	return ""
}

func resolveFileExt(it embyItem) string {
	if ext := strings.ToLower(path.Ext(strings.TrimSpace(it.Path))); ext != "" && ext != ".strm" {
		return ext
	}
	for _, ms := range it.MediaSources {
		if ext := strings.ToLower(path.Ext(strings.TrimSpace(ms.Path))); ext != "" && ext != ".strm" {
			return ext
		}
		if c := normalizeContainer(ms.Container); c != "" {
			return "." + c
		}
	}
	if c := normalizeContainer(it.Container); c != "" {
		return "." + c
	}
	if ext := strings.ToLower(path.Ext(strings.TrimSpace(it.Name))); ext != "" && ext != ".strm" {
		return ext
	}
	if strings.EqualFold(it.MediaType, "Video") || strings.EqualFold(it.Type, "Movie") || strings.EqualFold(it.Type, "Episode") {
		return ".mkv"
	}
	return ""
}

func resolveItemSize(it embyItem) int64 {
	if isFolderItem(it) {
		return 0
	}
	if it.Size > 0 {
		return it.Size
	}
	for _, ms := range it.MediaSources {
		if ms.Size > 0 {
			return ms.Size
		}
	}
	return 0
}

func buildVirtualPageObjs(parentID, parentPath, seriesID, seasonID string, total, pageSize int) []model.Obj {
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	numPages := (total + pageSize - 1) / pageSize
	width := len(strconv.Itoa(numPages))
	if width < 2 {
		width = 2
	}
	now := time.Now()
	objs := make([]model.Obj, 0, numPages)
	for i := 0; i < numPages; i++ {
		start := i * pageSize
		end := start + pageSize
		if end > total {
			end = total
		}
		name := fmt.Sprintf("Page %0*d (%d-%d)", width, i+1, start+1, end)
		objs = append(objs, &embyObj{
			Object: model.Object{
				ID:       fmt.Sprintf("%s:page:%d:%d", parentID, start, end-start),
				Name:     name,
				Path:     path.Join(parentPath, name),
				Modified: now,
				IsFolder: true,
			},
			ItemType:    "VirtualPage",
			SeriesID:    seriesID,
			SeasonID:    seasonID,
			VirtualPage: true,
			PageParent:  parentID,
			StartIndex:  start,
			PageLimit:   end - start,
		})
	}
	return objs
}
