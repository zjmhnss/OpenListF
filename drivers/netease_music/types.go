package netease_music

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/sign"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils/random"
	"github.com/OpenListTeam/OpenList/v4/server/common"
)

type HostsResp struct {
	Upload []string `json:"upload"`
}

type CommonResp struct {
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Message string `json:"message"`
}

func (r CommonResp) errMsg() string {
	if r.Msg != "" {
		return r.Msg
	}
	return r.Message
}

type SongResp struct {
	CommonResp
	Data []struct {
		Code int    `json:"code"`
		Url  string `json:"url"`
	} `json:"data"`
}

type DelResp struct {
	CommonResp
	SuccIds []any `json:"succIds"`
	FailIds []any `json:"failIds"`
}

type ListResp struct {
	Size    int64 `json:"size"`
	MaxSize int64 `json:"maxSize"`
	Data    []struct {
		AddTime    int64  `json:"addTime"`
		FileName   string `json:"fileName"`
		FileSize   int64  `json:"fileSize"`
		SongId     int64  `json:"songId"`
		SimpleSong struct {
			Al struct {
				PicUrl string `json:"picUrl"`
			} `json:"al"`
		} `json:"simpleSong"`
	} `json:"data"`
}

type LyricObj struct {
	model.Object
	lyric string
}

func (lrc *LyricObj) getProxyLink(ctx context.Context) *model.Link {
	rawURL := common.GetApiUrl(ctx) + "/p" + lrc.Path
	rawURL = utils.EncodePath(rawURL, true) + "?type=parsed&sign=" + sign.Sign(lrc.Path)
	return &model.Link{URL: rawURL}
}

func (lrc *LyricObj) getLyricLink() *model.Link {
	return &model.Link{
		RangeReader: stream.GetRangeReaderFromMFile(int64(len(lrc.lyric)), strings.NewReader(lrc.lyric)),
	}
}

type ReqOption struct {
	crypto  string
	stream  model.FileStreamer
	up      driver.UpdateProgress
	ctx     context.Context
	data    map[string]string
	headers map[string]string
	cookies []*http.Cookie
	url     string
}

type Characteristic map[string]string

var characteristicCookieKeys = map[string]struct{}{
	"osver":       {},
	"deviceId":    {},
	"mobilename":  {},
	"appver":      {},
	"versioncode": {},
	"buildver":    {},
	"resolution":  {},
	"os":          {},
	"channel":     {},
	"NMTID":       {},
}

func (ch *Characteristic) fromDriver(d *NeteaseMusic) *Characteristic {
	*ch = map[string]string{
		"osver":       "",
		"deviceId":    "",
		"mobilename":  "",
		"appver":      "8.9.70",
		"versioncode": "140",
		"buildver":    strconv.FormatInt(time.Now().Unix(), 10),
		"resolution":  "1920x1080",
		"__csrf":      d.csrfToken,
		"os":          "android",
		"channel":     "",
		"requestId":   fmt.Sprintf("%d_%04d", time.Now().UnixMilli(), random.RangeInt64(0, 1000)),
		"MUSIC_U":     d.musicU,
	}
	return ch
}

func (ch *Characteristic) applyCookies(baseCookies []*http.Cookie, overrides []*http.Cookie) {
	for _, c := range baseCookies {
		if _, ok := characteristicCookieKeys[c.Name]; ok && c.Value != "" {
			(*ch)[c.Name] = c.Value
		}
	}
	for _, c := range overrides {
		if c != nil && c.Name != "" {
			(*ch)[c.Name] = c.Value
		}
	}
}

func (ch Characteristic) toCookies() []*http.Cookie {
	keys := make([]string, 0, len(ch))
	for k, v := range ch {
		if v != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	cookies := make([]*http.Cookie, 0, len(keys))
	for _, k := range keys {
		cookies = append(cookies, &http.Cookie{Name: k, Value: ch[k]})
	}
	return cookies
}

func (ch *Characteristic) merge(data map[string]string) map[string]interface{} {
	body := map[string]interface{}{
		"header": ch,
		"e_r":    false,
	}
	for k, v := range data {
		body[k] = v
	}
	return body
}
