package emby

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

type Emby struct {
	model.Storage
	Addition

	client *http.Client
	token  string
	userID string
}

func (d *Emby) Config() driver.Config {
	return config
}

func (d *Emby) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Emby) Init(ctx context.Context) error {
	d.URL = strings.TrimRight(strings.TrimSpace(d.URL), "/")
	if d.URL == "" {
		return fmt.Errorf("url is required")
	}

	d.RootFolderID = strings.TrimSpace(d.RootFolderID)
	if d.client == nil {
		d.client = base.HttpClient
	}
	d.token = strings.TrimSpace(d.ApiKey)
	d.userID = strings.TrimSpace(d.UserID)

	if d.token != "" {
		if d.userID == "" {
			return fmt.Errorf("user_id is required when api_key is set")
		}
		op.MustSaveDriverStorage(d)
		return nil
	}

	if strings.TrimSpace(d.Username) == "" {
		return fmt.Errorf("please provide api_key+user_id or username(+password)")
	}

	if err := d.login(ctx); err != nil {
		return err
	}

	d.ApiKey = d.token
	d.UserID = d.userID
	op.MustSaveDriverStorage(d)
	return nil
}

func (d *Emby) Drop(ctx context.Context) error {
	return nil
}

func (d *Emby) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	parentPath := "/"
	if dir != nil && strings.TrimSpace(dir.GetPath()) != "" {
		parentPath = dir.GetPath()
	}

	if eo, ok := dir.(*embyObj); ok {
		if eo.VirtualPage {
			return d.listVirtualPage(ctx, eo, parentPath)
		}
		if strings.EqualFold(eo.ItemType, "Series") {
			return d.listSeries(ctx, eo.ID, parentPath)
		}
		if strings.EqualFold(eo.ItemType, "Season") && eo.SeriesID != "" {
			return d.listSeasonEpisodes(ctx, eo.SeriesID, eo.ID, parentPath)
		}
		return d.listFolder(ctx, eo.ID, parentPath)
	}

	rootID := strings.TrimSpace(d.RootFolderID)
	if dir != nil && strings.TrimSpace(dir.GetID()) != "" {
		rootID = strings.TrimSpace(dir.GetID())
	}
	isRoot := dir == nil || strings.TrimSpace(dir.GetPath()) == "" || strings.TrimSpace(dir.GetPath()) == "/"

	if isRoot && (rootID == "" || rootID == "/" || rootID == "0") {
		views, err := d.getViews(ctx)
		if err != nil {
			return nil, err
		}
		return d.itemsToObjs(views.Items, parentPath, ""), nil
	}

	if isRoot && rootID == "1" {
		objs, err := d.listFolder(ctx, "1", parentPath)
		if err == nil && len(objs) == 0 {
			views, viewErr := d.getViews(ctx)
			if viewErr != nil {
				return nil, viewErr
			}
			return d.itemsToObjs(views.Items, parentPath, ""), nil
		}
		return objs, err
	}

	return d.listFolder(ctx, rootID, parentPath)
}

func (d *Emby) listFolder(ctx context.Context, parentID, parentPath string) ([]model.Obj, error) {
	pageSize := d.effectivePageSize()
	first, err := d.getItemsPage(ctx, parentID, 0, pageSize)
	if err != nil {
		return nil, err
	}
	if first.TotalRecordCount > pageSize && len(first.Items) < first.TotalRecordCount {
		return buildVirtualPageObjs(parentID, parentPath, "", "", first.TotalRecordCount, pageSize), nil
	}
	limit := pageSize
	if len(first.Items) >= first.TotalRecordCount {
		limit = 0
	}
	items, err := collectPageItems(first, 0, limit, func(start, lim int) (*listResp, error) {
		return d.getItemsPage(ctx, parentID, start, lim)
	})
	if err != nil {
		return nil, err
	}
	return d.itemsToObjs(items, parentPath, ""), nil
}

func (d *Emby) listSeries(ctx context.Context, seriesID, parentPath string) ([]model.Obj, error) {
	seasons, err := d.getSeasons(ctx, seriesID)
	if err == nil && seasons != nil && len(seasons.Items) > 0 {
		for i := range seasons.Items {
			seasons.Items[i].IsFolder = true
			if strings.TrimSpace(seasons.Items[i].Type) == "" {
				seasons.Items[i].Type = "Season"
			}
		}
		return d.itemsToObjs(seasons.Items, parentPath, seriesID), nil
	}
	return d.listFolder(ctx, seriesID, parentPath)
}

func (d *Emby) listSeasonEpisodes(ctx context.Context, seriesID, seasonID, parentPath string) ([]model.Obj, error) {
	pageSize := d.effectivePageSize()
	first, err := d.getEpisodesPage(ctx, seriesID, seasonID, 0, pageSize)
	if err != nil || first == nil || len(first.Items) == 0 {
		return d.listFolder(ctx, seasonID, parentPath)
	}
	if first.TotalRecordCount > pageSize && len(first.Items) < first.TotalRecordCount {
		return buildVirtualPageObjs(seasonID, parentPath, seriesID, seasonID, first.TotalRecordCount, pageSize), nil
	}
	limit := pageSize
	if len(first.Items) >= first.TotalRecordCount {
		limit = 0
	}
	items, err := collectPageItems(first, 0, limit, func(start, lim int) (*listResp, error) {
		return d.getEpisodesPage(ctx, seriesID, seasonID, start, lim)
	})
	if err != nil {
		return nil, err
	}
	return d.itemsToObjs(items, parentPath, seriesID), nil
}

func (d *Emby) listVirtualPage(ctx context.Context, eo *embyObj, parentPath string) ([]model.Obj, error) {
	pageLimit := eo.PageLimit
	if pageLimit <= 0 {
		pageLimit = d.effectivePageSize()
	}
	if eo.SeriesID != "" && eo.SeasonID != "" {
		first, err := d.getEpisodesPage(ctx, eo.SeriesID, eo.SeasonID, eo.StartIndex, pageLimit)
		if err != nil {
			return nil, err
		}
		items, err := collectPageItems(first, eo.StartIndex, pageLimit, func(start, lim int) (*listResp, error) {
			return d.getEpisodesPage(ctx, eo.SeriesID, eo.SeasonID, start, lim)
		})
		if err != nil {
			return nil, err
		}
		return d.itemsToObjs(items, parentPath, eo.SeriesID), nil
	}
	first, err := d.getItemsPage(ctx, eo.PageParent, eo.StartIndex, pageLimit)
	if err != nil {
		return nil, err
	}
	items, err := collectPageItems(first, eo.StartIndex, pageLimit, func(start, lim int) (*listResp, error) {
		return d.getItemsPage(ctx, eo.PageParent, start, lim)
	})
	if err != nil {
		return nil, err
	}
	return d.itemsToObjs(items, parentPath, ""), nil
}

func (d *Emby) itemsToObjs(items []embyItem, parentPath, fallbackSeriesID string) []model.Obj {
	objs := make([]model.Obj, 0, len(items))
	for _, it := range items {
		modified := time.Now()
		if it.DateCreated != "" {
			if t, parseErr := time.Parse(time.RFC3339Nano, it.DateCreated); parseErr == nil {
				modified = t
			}
		}

		name := strings.TrimSpace(it.Name)
		id := strings.TrimSpace(it.ID)
		isFolder := isFolderItem(it)
		displayName := name
		if name != "" && id != "" {
			if isFolder {
				displayName = fmt.Sprintf("%s (ID%s)", name, id)
			} else {
				ext := resolveFileExt(it)
				baseName := name
				if nameExt := path.Ext(name); nameExt != "" {
					baseName = strings.TrimSpace(strings.TrimSuffix(name, nameExt))
				}

				episodeCode := ""
				if m := episodeCodeRegexp.FindString(baseName); m != "" {
					episodeCode = strings.ToUpper(m)
				} else if it.ParentIndex > 0 && it.IndexNumber > 0 {
					episodeCode = fmt.Sprintf("S%02dE%02d", it.ParentIndex, it.IndexNumber)
				}

				title := strings.TrimSpace(baseName)
				if episodeCode != "" {
					title = strings.TrimSpace(episodeCodeRegexp.ReplaceAllString(title, ""))
					title = strings.TrimSpace(strings.Trim(title, "-_:[]() "))
				}

				series := strings.TrimSpace(it.SeriesName)
				if series == "" && episodeCode != "" {
					if idx := strings.Index(title, " - "); idx > 0 {
						series = strings.TrimSpace(title[:idx])
						title = strings.TrimSpace(title[idx+3:])
					}
				}

				core := title
				if series != "" {
					if title == "" || strings.EqualFold(series, title) {
						core = series
					} else {
						core = series + " " + title
					}
				}
				if core == "" {
					core = baseName
				}

				if episodeCode != "" {
					core = fmt.Sprintf("%s - [%s]", core, episodeCode)
				}
				if ext == "" {
					displayName = fmt.Sprintf("%s (ID%s)", core, id)
				} else {
					displayName = fmt.Sprintf("%s (ID%s)%s", core, id, ext)
				}
			}
		}

		seriesID := strings.TrimSpace(it.SeriesID)
		if seriesID == "" {
			seriesID = fallbackSeriesID
		}
		seasonID := ""
		if strings.EqualFold(it.Type, "Season") {
			seasonID = id
		}

		obj := &embyObj{
			Object: model.Object{
				ID:       id,
				Name:     displayName,
				Path:     path.Join(parentPath, displayName),
				Size:     resolveItemSize(it),
				Modified: modified,
				IsFolder: isFolder,
			},
			ItemType: strings.TrimSpace(it.Type),
			SeriesID: seriesID,
			SeasonID: seasonID,
		}
		if isFolder {
			obj.Size = 0
		}
		objs = append(objs, obj)
	}
	return objs
}

func (d *Emby) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file.IsDir() {
		return nil, errs.NotFile
	}
	fileID := strings.TrimSpace(file.GetID())
	if fileID == "" {
		return nil, fmt.Errorf("invalid file id")
	}

	linkMethod := strings.ToLower(strings.TrimSpace(d.LinkMethod))
	useDownload := linkMethod == "download"

	mediaSourceID := ""
	mediaContainer := ""
	if !useDownload {
		detailURL, parseErr := buildEmbyURL(d.URL, "Users", d.userID, "Items", fileID)
		if parseErr == nil {
			q := detailURL.Query()
			q.Set("Fields", "MediaSources")
			detailURL.RawQuery = q.Encode()

			var detail itemDetailResp
			if getErr := d.doGetJSON(ctx, detailURL.String(), &detail); getErr == nil && len(detail.MediaSources) > 0 {
				for _, ms := range detail.MediaSources {
					if strings.TrimSpace(ms.ID) != "" && ms.SupportsDirectStream {
						mediaSourceID = strings.TrimSpace(ms.ID)
						mediaContainer = extractMediaSourceContainer(ms)
						break
					}
				}
				if mediaSourceID == "" {
					for _, ms := range detail.MediaSources {
						if strings.TrimSpace(ms.ID) != "" {
							mediaSourceID = strings.TrimSpace(ms.ID)
							mediaContainer = extractMediaSourceContainer(ms)
							break
						}
					}
				}
			}
		}
	}

	var (
		u   *url.URL
		err error
	)
	if useDownload {
		u, err = buildEmbyURL(d.URL, "Items", fileID, "Download")
	} else if mediaContainer != "" {
		u, err = buildEmbyURL(d.URL, "Videos", fileID, "stream."+mediaContainer)
	} else {
		u, err = buildEmbyURL(d.URL, "Videos", fileID, "stream")
	}
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if mediaSourceID != "" {
		q.Set("MediaSourceId", mediaSourceID)
	}
	if !useDownload {
		q.Set("Static", "true")
	}
	u.RawQuery = q.Encode()

	hideMode := strings.ToLower(strings.TrimSpace(d.HideApiKey))
	if hideMode == "" {
		hideMode = "auto"
	}

	if hideMode != "off" {
		if resolved, ttl, ok := d.resolveRedirectURL(ctx, u.String()); ok {
			if hideMode != "strict" || !urlContainsSecret(resolved, d.token) {
				return &model.Link{
					URL:        resolved,
					Expiration: &ttl,
					Header: http.Header{
						"User-Agent": []string{base.UserAgent},
					},
				}, nil
			}
		}
	}

	if hideMode == "strict" {
		return &model.Link{
			URL: u.String(),
			Header: http.Header{
				"User-Agent":   []string{base.UserAgent},
				"X-Emby-Token": []string{d.token},
			},
		}, nil
	}

	q.Set("api_key", d.token)
	u.RawQuery = q.Encode()
	return &model.Link{
		URL: u.String(),
		Header: http.Header{
			"User-Agent": []string{base.UserAgent},
		},
	}, nil
}

var _ driver.Driver = (*Emby)(nil)
