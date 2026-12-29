package netease_music

import (
	"crypto/aes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
)

var requestIDPattern = regexp.MustCompile(`^\d+_\d{4}$`)

func setupTestResty(t *testing.T) {
	t.Helper()
	prev := base.RestyClient
	base.RestyClient = resty.New()
	t.Cleanup(func() {
		base.RestyClient = prev
	})
}

func newTestDriver(serverURL, cookie string) *NeteaseMusic {
	d := &NeteaseMusic{
		Addition:   Addition{Cookie: cookie},
		apiBaseURL: serverURL,
	}
	d.csrfToken = d.Addition.getCookie("__csrf")
	d.musicU = d.Addition.getCookie("MUSIC_U")
	return d
}

func decryptEAPIParams(t *testing.T, hexParams string) (string, map[string]any) {
	t.Helper()
	if hexParams == "" {
		t.Fatal("missing params form field")
	}
	if strings.ToUpper(hexParams) != hexParams {
		t.Fatalf("expected uppercase hex params, got %q", hexParams)
	}
	ciphertext, err := hex.DecodeString(hexParams)
	if err != nil {
		t.Fatalf("decode hex params: %v", err)
	}
	block, err := aes.NewCipher(aesKeyPending(eapiKey))
	if err != nil {
		t.Fatalf("new aes cipher: %v", err)
	}
	bs := block.BlockSize()
	if len(ciphertext) == 0 || len(ciphertext)%bs != 0 {
		t.Fatalf("invalid ciphertext length: %d", len(ciphertext))
	}
	plaintext := make([]byte, len(ciphertext))
	for i := 0; i < len(ciphertext); i += bs {
		block.Decrypt(plaintext[i:i+bs], ciphertext[i:i+bs])
	}
	padLen := int(plaintext[len(plaintext)-1])
	if padLen == 0 || padLen > bs || padLen > len(plaintext) {
		t.Fatalf("invalid pkcs7 padding length: %d", padLen)
	}
	for _, b := range plaintext[len(plaintext)-padLen:] {
		if int(b) != padLen {
			t.Fatalf("invalid pkcs7 padding byte: %d", b)
		}
	}
	plaintext = plaintext[:len(plaintext)-padLen]

	parts := strings.Split(string(plaintext), "-36cd479b6b5-")
	if len(parts) != 3 {
		t.Fatalf("expected 3 eapi segments, got %d (%q)", len(parts), string(plaintext))
	}
	urlPath, jsonText, digest := parts[0], parts[1], parts[2]
	sum := md5.Sum([]byte("nobody" + urlPath + "use" + jsonText + "md5forencrypt"))
	expectedDigest := hex.EncodeToString(sum[:])
	if digest != expectedDigest {
		t.Fatalf("eapi md5 digest mismatch: got %s, want %s", digest, expectedDigest)
	}

	var payload map[string]any
	if err := utils.Json.Unmarshal([]byte(jsonText), &payload); err != nil {
		t.Fatalf("unmarshal eapi payload %q: %v", jsonText, err)
	}
	return urlPath, payload
}

func cookieCounts(header string) (map[string]int, map[string]string) {
	counts := make(map[string]int)
	values := make(map[string]string)
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		counts[name]++
		values[name] = value
	}
	return counts, values
}

func TestGetSongLinkEAPIAndHTTPSUpgrade(t *testing.T) {
	setupTestResty(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/eapi/song/enhance/player/url" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}

		counts, values := cookieCounts(r.Header.Get("Cookie"))
		if counts["os"] != 1 || values["os"] != "pc" {
			t.Errorf("expected single os=pc cookie, got header=%q", r.Header.Get("Cookie"))
		}
		if counts["MUSIC_U"] != 1 || values["MUSIC_U"] != "test-music-u" {
			t.Errorf("expected single MUSIC_U=test-music-u cookie, got header=%q", r.Header.Get("Cookie"))
		}
		if counts["__csrf"] != 1 || values["__csrf"] != "test-csrf" {
			t.Errorf("expected single __csrf=test-csrf cookie, got header=%q", r.Header.Get("Cookie"))
		}

		signPath, payload := decryptEAPIParams(t, r.FormValue("params"))
		if signPath != "/api/song/enhance/player/url" {
			t.Errorf("unexpected sign path: %s", signPath)
		}
		if payload["ids"] != "[12345]" {
			t.Errorf("unexpected ids: %#v", payload["ids"])
		}
		if payload["br"] != "999000" {
			t.Errorf("unexpected br: %#v", payload["br"])
		}
		if er, ok := payload["e_r"].(bool); !ok || er {
			t.Errorf("expected e_r=false, got %#v", payload["e_r"])
		}

		header, ok := payload["header"].(map[string]any)
		if !ok {
			t.Fatalf("expected header map, got %#v", payload["header"])
		}
		if header["os"] != "pc" {
			t.Errorf("expected header.os=pc, got %#v", header["os"])
		}
		if header["MUSIC_U"] != "test-music-u" {
			t.Errorf("expected header.MUSIC_U=test-music-u, got %#v", header["MUSIC_U"])
		}
		if header["__csrf"] != "test-csrf" {
			t.Errorf("expected header.__csrf=test-csrf, got %#v", header["__csrf"])
		}
		reqID, _ := header["requestId"].(string)
		if !requestIDPattern.MatchString(reqID) {
			t.Errorf("unexpected requestId format: %q", reqID)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":[{"code":200,"url":"http://m703.music.126.net/a/b.flac"}]}`))
	}))
	defer srv.Close()

	d := newTestDriver(srv.URL, "os=web; MUSIC_U=test-music-u; __csrf=test-csrf")
	link, err := d.getSongLink(&model.Object{ID: "12345"})
	if err != nil {
		t.Fatalf("getSongLink failed: %v", err)
	}
	if link.URL != "https://m703.music.126.net/a/b.flac" {
		t.Fatalf("expected upgraded https URL, got %q", link.URL)
	}
}

func TestGetSongLinkAlreadyHTTPS(t *testing.T) {
	setupTestResty(t)

	const wantURL = "https://m801.music.126.net/a/b.flac?token=1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200,"data":[{"code":200,"url":"` + wantURL + `"}]}`))
	}))
	defer srv.Close()

	d := newTestDriver(srv.URL, "MUSIC_U=u; __csrf=c")
	link, err := d.getSongLink(&model.Object{ID: "12345"})
	if err != nil {
		t.Fatalf("getSongLink failed: %v", err)
	}
	if link.URL != wantURL {
		t.Fatalf("expected URL %q, got %q", wantURL, link.URL)
	}
}

func TestGetSongLinkHTTPError502HTML(t *testing.T) {
	setupTestResty(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html><head><title>502 Bad Gateway</title></head><body>502</body></html>`))
	}))
	defer srv.Close()

	d := newTestDriver(srv.URL, "MUSIC_U=u; __csrf=c")
	_, err := d.getSongLink(&model.Object{ID: "12345"})
	if err == nil {
		t.Fatal("expected error for HTTP 502")
	}
	if !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("expected HTTP 502 error, got %v", err)
	}
	if strings.Contains(err.Error(), "readObjectStart") || strings.Contains(err.Error(), "found <") {
		t.Fatalf("expected HTTP error instead of JSON parse error, got %v", err)
	}
}

func TestGetSongLinkAPIErrors(t *testing.T) {
	setupTestResty(t)

	cases := []struct {
		name        string
		body        string
		wantErrIs   error
		wantContain string
	}{
		{
			name:        "non-200 top-level code",
			body:        `{"code":301,"msg":"need login","data":[]}`,
			wantContain: "code 301",
		},
		{
			name:      "empty data",
			body:      `{"code":200,"data":[]}`,
			wantErrIs: errs.ObjectNotFound,
		},
		{
			name:        "null url with item code 404",
			body:        `{"code":200,"data":[{"code":404,"url":null}]}`,
			wantContain: "code 404",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			d := newTestDriver(srv.URL, "MUSIC_U=u; __csrf=c")
			_, err := d.getSongLink(&model.Object{ID: "12345"})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("expected error %v, got %v", tc.wantErrIs, err)
			}
			if tc.wantContain != "" && !strings.Contains(err.Error(), tc.wantContain) {
				t.Fatalf("expected error containing %q, got %v", tc.wantContain, err)
			}
		})
	}
}

func TestRemoveSongObjEAPI(t *testing.T) {
	setupTestResty(t)

	t.Run("success", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/eapi/cloud/del" {
				t.Errorf("unexpected path: %s", r.URL.Path)
			}
			if err := r.ParseForm(); err != nil {
				t.Fatalf("parse form: %v", err)
			}
			signPath, payload := decryptEAPIParams(t, r.FormValue("params"))
			if signPath != "/api/cloud/del" {
				t.Errorf("unexpected sign path: %s", signPath)
			}
			if payload["songIds"] != "[12345]" {
				t.Errorf("unexpected songIds: %#v", payload["songIds"])
			}
			if er, ok := payload["e_r"].(bool); !ok || er {
				t.Errorf("expected e_r=false, got %#v", payload["e_r"])
			}
			header, ok := payload["header"].(map[string]any)
			if !ok || header["os"] != "pc" {
				t.Errorf("expected header.os=pc, got %#v", payload["header"])
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"succIds":[12345],"failIds":[],"code":200}`))
		}))
		defer srv.Close()

		d := newTestDriver(srv.URL, "MUSIC_U=u; __csrf=c")
		if err := d.removeSongObj(&model.Object{ID: "12345"}); err != nil {
			t.Fatalf("removeSongObj failed: %v", err)
		}
	})

	errCases := []struct {
		name        string
		body        string
		wantContain string
	}{
		{
			name:        "empty body",
			body:        "",
			wantContain: "empty response",
		},
		{
			name:        "non-200 code",
			body:        `{"code":400,"msg":"bad request"}`,
			wantContain: "code 400",
		},
		{
			name:        "non-empty failIds",
			body:        `{"succIds":[],"failIds":[12345],"code":200}`,
			wantContain: "12345",
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			d := newTestDriver(srv.URL, "MUSIC_U=u; __csrf=c")
			err := d.removeSongObj(&model.Object{ID: "12345"})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantContain) {
				t.Fatalf("expected error containing %q, got %v", tc.wantContain, err)
			}
		})
	}
}

func TestRequestEAPIAutoDerivesPath(t *testing.T) {
	setupTestResty(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/eapi/v1/cloud/get" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		signPath, payload := decryptEAPIParams(t, r.FormValue("params"))
		if signPath != "/api/v1/cloud/get" {
			t.Errorf("unexpected derived sign path: %s", signPath)
		}
		if payload["limit"] != "10" {
			t.Errorf("unexpected limit: %#v", payload["limit"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":200}`))
	}))
	defer srv.Close()

	d := newTestDriver(srv.URL, "MUSIC_U=u; __csrf=c")
	_, err := d.request(srv.URL+"/weapi/v1/cloud/get", http.MethodPost, ReqOption{
		crypto: "eapi",
		data: map[string]string{
			"limit":  "10",
			"offset": "0",
		},
	})
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
}

func TestRSAEncryptFixedLength(t *testing.T) {
	for i := 0; i < 64; i++ {
		secretKey, _ := getSecretKey()
		encrypted := rsaEncrypt(secretKey, publicKey)
		if len(encrypted) != 128 {
			t.Fatalf("iteration %d: expected 128-byte RSA output, got %d", i, len(encrypted))
		}
		res := weapi(map[string]string{"id": "12345"})
		if len(res["encSecKey"]) != 256 {
			t.Fatalf("iteration %d: expected 256-char hex encSecKey, got %d", i, len(res["encSecKey"]))
		}
	}
}
