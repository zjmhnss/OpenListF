package emby

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

type Addition struct {
	driver.RootID
	URL        string `json:"url" required:"true"`
	ApiKey     string `json:"api_key"`
	UserID     string `json:"user_id"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	LinkMethod string `json:"link_method" type:"select" options:"stream,download" default:"stream"`
	PageSize   int    `json:"page_size" type:"number" default:"500" help:"Max items per directory/page (default 500); large libraries are split into virtual page folders"`
	HideApiKey string `json:"hide_api_key" type:"select" options:"auto,strict,off" default:"auto" help:"auto: pre-resolve 302 redirects to hide api_key (fallback to query api_key if upstream streams directly); strict: never put api_key in returned URL (uses 302 redirect or X-Emby-Token header); off: legacy query api_key"`
}

var config = driver.Config{
	Name:        "Emby",
	LocalSort:   true,
	NoUpload:    true,
	DefaultRoot: "",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Emby{}
	})
}
