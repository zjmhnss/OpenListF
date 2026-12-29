package netease_music

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	neturl "net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

var apiPrefixRe = regexp.MustCompile(`/\w*api/`)

func (d *NeteaseMusic) baseURL() string {
	if d.apiBaseURL != "" {
		return strings.TrimRight(d.apiBaseURL, "/")
	}
	return "https://music.163.com"
}

func parseCookieString(raw string) []*http.Cookie {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ";")
	cookies := make([]*http.Cookie, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			continue
		}
		cookies = append(cookies, &http.Cookie{
			Name:  name,
			Value: strings.TrimSpace(value),
		})
	}
	return cookies
}

func mergeCookies(groups ...[]*http.Cookie) string {
	order := make([]string, 0)
	values := make(map[string]string)
	for _, group := range groups {
		for _, c := range group {
			if c == nil || c.Name == "" {
				continue
			}
			if _, exists := values[c.Name]; !exists {
				order = append(order, c.Name)
			}
			values[c.Name] = c.Value
		}
	}
	if len(order) == 0 {
		return ""
	}
	pairs := make([]string, 0, len(order))
	for _, name := range order {
		pairs = append(pairs, name+"="+values[name])
	}
	return strings.Join(pairs, "; ")
}

func eapiSignPath(rawURL, optURL string) (string, error) {
	if optURL != "" {
		return optURL, nil
	}
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return "", err
	}
	return apiPrefixRe.ReplaceAllString(u.Path, "/api/"), nil
}

func (d *NeteaseMusic) request(rawURL, method string, opt ReqOption) ([]byte, error) {
	req := base.RestyClient.R()

	baseCookies := parseCookieString(d.Addition.Cookie)

	if strings.Contains(rawURL, "music.163.com") {
		req.SetHeader("Referer", "https://music.163.com")
	}

	if opt.headers != nil {
		for header, value := range opt.headers {
			req.SetHeader(header, value)
		}
	}

	data := opt.data
	var cookieHeader string
	if opt.crypto == "weapi" {
		cookieHeader = mergeCookies(baseCookies, opt.cookies)
		weapiData := make(map[string]string, len(data)+1)
		for k, v := range data {
			weapiData[k] = v
		}
		if _, exists := weapiData["csrf_token"]; !exists && d.csrfToken != "" {
			weapiData["csrf_token"] = d.csrfToken
		}
		data = weapi(weapiData)
		rawURL = apiPrefixRe.ReplaceAllString(rawURL, "/weapi/")
	} else if opt.crypto == "eapi" {
		ch := new(Characteristic).fromDriver(d)
		ch.applyCookies(baseCookies, opt.cookies)
		cookieHeader = mergeCookies(baseCookies, ch.toCookies(), opt.cookies)
		signPath, err := eapiSignPath(rawURL, opt.url)
		if err != nil {
			return nil, err
		}
		data = eapi(signPath, ch.merge(data))
		rawURL = apiPrefixRe.ReplaceAllString(rawURL, "/eapi/")
	} else if opt.crypto == "linuxapi" {
		cookieHeader = mergeCookies(baseCookies, opt.cookies)
		data = linuxapi(map[string]interface{}{
			"url":    apiPrefixRe.ReplaceAllString(rawURL, "/api/"),
			"method": method,
			"params": data,
		})
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/60.0.3112.90 Safari/537.36")
		rawURL = "https://music.163.com/api/linux/forward"
	} else {
		cookieHeader = mergeCookies(baseCookies, opt.cookies)
	}

	if cookieHeader != "" {
		req.SetHeader("Cookie", cookieHeader)
	}

	if opt.ctx != nil {
		req.SetContext(opt.ctx)
	}
	if method == http.MethodPost {
		if opt.stream != nil {
			if opt.up == nil {
				opt.up = func(_ float64) {}
			}
			req.SetContentLength(true)
			req.SetBody(driver.NewLimitedUploadStream(opt.ctx, &driver.ReaderUpdatingProgress{
				Reader:         opt.stream,
				UpdateProgress: opt.up,
			}))
		} else {
			req.SetFormData(data)
		}
		res, err := req.Post(rawURL)
		if err != nil {
			return nil, err
		}
		if res.IsError() {
			return nil, fmt.Errorf("netease music request failed with HTTP %d", res.StatusCode())
		}
		return res.Body(), nil
	}

	if method == http.MethodGet {
		res, err := req.Get(rawURL)
		if err != nil {
			return nil, err
		}
		if res.IsError() {
			return nil, fmt.Errorf("netease music request failed with HTTP %d", res.StatusCode())
		}
		return res.Body(), nil
	}

	return nil, errs.NotImplement
}

func (d *NeteaseMusic) getSongObjs(args model.ListArgs) ([]model.Obj, error) {
	body, err := d.request("https://music.163.com/weapi/v1/cloud/get", http.MethodPost, ReqOption{
		crypto: "weapi",
		data: map[string]string{
			"limit":  strconv.FormatUint(d.Addition.SongLimit, 10),
			"offset": "0",
		},
		cookies: []*http.Cookie{
			{Name: "os", Value: "pc"},
		},
	})
	if err != nil {
		return nil, err
	}

	var resp ListResp
	err = utils.Json.Unmarshal(body, &resp)
	if err != nil {
		return nil, err
	}

	d.fileMapByName = make(map[string]model.Obj)
	files := make([]model.Obj, 0, len(resp.Data))
	for _, f := range resp.Data {
		song := &model.ObjThumb{
			Object: model.Object{
				IsFolder: false,
				Size:     f.FileSize,
				Name:     f.FileName,
				Modified: time.UnixMilli(f.AddTime),
				ID:       strconv.FormatInt(f.SongId, 10),
			},
			Thumbnail: model.Thumbnail{Thumbnail: f.SimpleSong.Al.PicUrl},
		}
		d.fileMapByName[song.Name] = song
		files = append(files, song)

		// map song id for lyric
		lrcName := strings.Split(f.FileName, ".")[0] + ".lrc"
		lrc := &model.Object{
			IsFolder: false,
			Name:     lrcName,
			Path:     path.Join(args.ReqPath, lrcName),
			ID:       strconv.FormatInt(f.SongId, 10),
		}
		d.fileMapByName[lrc.Name] = lrc
	}

	return files, nil
}

func (d *NeteaseMusic) getSongLink(file model.Obj) (*model.Link, error) {
	body, err := d.request(
		d.baseURL()+"/api/song/enhance/player/url", http.MethodPost, ReqOption{
			crypto: "eapi",
			url:    "/api/song/enhance/player/url",
			data: map[string]string{
				"ids": "[" + file.GetID() + "]",
				"br":  "999000",
			},
			cookies: []*http.Cookie{
				{Name: "os", Value: "pc"},
			},
		},
	)
	if err != nil {
		return nil, err
	}

	var resp SongResp
	err = utils.Json.Unmarshal(body, &resp)
	if err != nil {
		return nil, err
	}

	if resp.Code != 0 && resp.Code != http.StatusOK {
		return nil, fmt.Errorf("netease music get song link failed (code %d): %s", resp.Code, resp.errMsg())
	}

	if len(resp.Data) < 1 {
		return nil, errs.ObjectNotFound
	}

	songURL := resp.Data[0].Url
	if songURL == "" {
		if resp.Data[0].Code != 0 && resp.Data[0].Code != http.StatusOK {
			return nil, fmt.Errorf("netease music song unavailable (code %d)", resp.Data[0].Code)
		}
		return nil, errs.ObjectNotFound
	}

	if strings.HasPrefix(songURL, "http://") {
		songURL = "https://" + strings.TrimPrefix(songURL, "http://")
	}

	return &model.Link{URL: songURL}, nil
}

func (d *NeteaseMusic) getLyricObj(file model.Obj) (model.Obj, error) {
	if lrc, ok := file.(*LyricObj); ok {
		return lrc, nil
	}

	body, err := d.request(
		"https://music.163.com/api/song/lyric?_nmclfl=1", http.MethodPost, ReqOption{
			data: map[string]string{
				"id": file.GetID(),
				"tv": "-1",
				"lv": "-1",
				"rv": "-1",
				"kv": "-1",
			},
			cookies: []*http.Cookie{
				{Name: "os", Value: "ios"},
			},
		},
	)
	if err != nil {
		return nil, err
	}

	lyric := utils.Json.Get(body, "lrc", "lyric").ToString()

	return &LyricObj{
		lyric: lyric,
		Object: model.Object{
			IsFolder: false,
			ID:       file.GetID(),
			Name:     file.GetName(),
			Path:     file.GetPath(),
			Size:     int64(len(lyric)),
		},
	}, nil
}

func (d *NeteaseMusic) removeSongObj(file model.Obj) error {
	body, err := d.request(d.baseURL()+"/api/cloud/del", http.MethodPost, ReqOption{
		crypto: "eapi",
		url:    "/api/cloud/del",
		data: map[string]string{
			"songIds": "[" + file.GetID() + "]",
		},
		cookies: []*http.Cookie{
			{Name: "os", Value: "pc"},
		},
	})
	if err != nil {
		return err
	}

	if len(bytes.TrimSpace(body)) == 0 {
		return fmt.Errorf("netease music delete failed: empty response")
	}

	var resp DelResp
	err = utils.Json.Unmarshal(body, &resp)
	if err != nil {
		return err
	}

	if resp.Code != http.StatusOK {
		return fmt.Errorf("netease music delete failed (code %d): %s", resp.Code, resp.errMsg())
	}

	if len(resp.FailIds) > 0 {
		return fmt.Errorf("netease music delete failed for song %s", file.GetID())
	}

	return nil
}

func (d *NeteaseMusic) putSongStream(ctx context.Context, stream model.FileStreamer, up driver.UpdateProgress) error {
	tmp, err := stream.CacheFullAndWriter(&up, nil)
	if err != nil {
		return err
	}

	u := uploader{driver: d, file: tmp}

	err = u.init(stream)
	if err != nil {
		return err
	}

	err = u.checkIfExisted()
	if err != nil {
		return err
	}

	token, err := u.allocToken()
	if err != nil {
		return err
	}

	if u.meta.needUpload {
		err = u.upload(ctx, stream, up)
		if err != nil {
			return err
		}
	}

	err = u.publishInfo(token.resourceId)
	if err != nil {
		return err
	}

	return nil
}
