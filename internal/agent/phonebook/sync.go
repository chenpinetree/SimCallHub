package phonebook

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/chenpinetree/SimCallHub/internal/agent/store"
)

const (
	// DefaultVCardsTarballURL downloads the latest metowolf/vCards main branch snapshot.
	DefaultVCardsTarballURL = "https://api.github.com/repos/metowolf/vCards/tarball/HEAD"

	syncDirName     = "yellowpages"
	syncFileName    = "yellowpages.json"
	syncLogosDir    = "logos"
	syncLogoSize    = 96
	maxTarballBytes = 80 << 20 // 80 MB compressed download limit
	maxEntryBytes   = 4 << 20  // 4 MB per yaml/png entry
	maxTotalBytes   = 120 << 20
	maxSyncAttempts = 3
)

// SyncResult summarizes one online sync from metowolf/vCards.
type SyncResult struct {
	Source    string    `json:"source"`
	Added     int       `json:"added"`
	Updated   int       `json:"updated"`
	Total     int       `json:"total"`
	Logos     int       `json:"logos"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SyncFromVCards downloads the metowolf/vCards tarball, parses data/*/*.yaml
// and matching PNG logos, persists them under <dataDir>/yellowpages/, and
// returns a diff summary against the previous base directory.
func SyncFromVCards(ctx context.Context, dataDir, mirrorPrefix string) (SyncResult, error) {
	if strings.TrimSpace(dataDir) == "" {
		return SyncResult{}, errors.New("data directory is required")
	}
	targetURL := buildTarballURL(DefaultVCardsTarballURL, mirrorPrefix)
	return syncFromURL(ctx, dataDir, targetURL)
}

func buildTarballURL(rawURL, mirrorPrefix string) string {
	mirror := strings.TrimSpace(mirrorPrefix)
	if mirror == "" {
		mirror = strings.TrimSpace(os.Getenv("SIMCALLHUB_GITHUB_MIRROR"))
	}
	if mirror == "" {
		return rawURL
	}
	return strings.TrimRight(mirror, "/") + "/" + rawURL
}

func syncFromURL(ctx context.Context, dataDir, targetURL string) (SyncResult, error) {
	body, err := downloadTarball(ctx, targetURL)
	if err != nil {
		return SyncResult{}, err
	}
	rev, orgs, logoData, err := parseVCardsTarball(body)
	if err != nil {
		return SyncResult{}, err
	}
	if len(orgs) == 0 {
		return SyncResult{}, errors.New("未在上游压缩包中找到任何黄页数据 (data/*/*.yaml)")
	}

	source := "https://github.com/metowolf/vCards"
	if rev != "" {
		source += "@" + rev
	}
	now := time.Now().UTC()

	prev := LoadBase(dataDir)
	added, updated := diffOrgs(prev.Orgs, orgs)

	baseDir := filepath.Join(dataDir, syncDirName)
	logosPath := filepath.Join(baseDir, syncLogosDir)
	if err := os.MkdirAll(logosPath, 0o755); err != nil {
		return SyncResult{}, err
	}

	// Write new/updated logos and prune stale files no longer referenced.
	keep := make(map[string]bool, len(logoData))
	for name, data := range logoData {
		keep[name] = true
		dst := filepath.Join(logosPath, name)
		if _, statErr := os.Stat(dst); statErr == nil {
			continue // content-addressed filename already exists
		}
		if err := writeFileAtomic(dst, data, 0o644); err != nil {
			return SyncResult{}, err
		}
	}
	if entries, err := os.ReadDir(logosPath); err == nil {
		for _, e := range entries {
			if !e.IsDir() && !keep[e.Name()] {
				_ = os.Remove(filepath.Join(logosPath, e.Name()))
			}
		}
	}

	payload := YellowPages{
		Source:    source,
		UpdatedAt: now.Format(time.RFC3339),
		Orgs:      orgs,
	}
	rawJSON, err := json.MarshalIndent(payload, "", " ")
	if err != nil {
		return SyncResult{}, err
	}
	if err := writeFileAtomic(filepath.Join(baseDir, syncFileName), append(rawJSON, '\n'), 0o644); err != nil {
		return SyncResult{}, err
	}

	return SyncResult{
		Source:    source,
		Added:     added,
		Updated:   updated,
		Total:     len(orgs),
		Logos:     len(logoData),
		UpdatedAt: now,
	}, nil
}

func downloadTarball(ctx context.Context, targetURL string) ([]byte, error) {
	client := &http.Client{Timeout: 60 * time.Second}
	var lastErr error
	for attempt := 0; attempt < maxSyncAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "SimCallHub/yellowpages-sync")
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxTarballBytes+1))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if len(data) > maxTarballBytes {
			return nil, errors.New("上游压缩包超过大小限制")
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = fmt.Errorf("上游返回异常状态码 HTTP %d", resp.StatusCode)
			continue
		}
		return data, nil
	}
	return nil, fmt.Errorf("拉取 metowolf/vCards 失败: %w", lastErr)
}

func parseVCardsTarball(gzData []byte) (rev string, orgs []Org, logoData map[string][]byte, err error) {
	gzr, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		return "", nil, nil, fmt.Errorf("解压 gzip 失败: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	yamls := map[string][]byte{}
	pngs := map[string][]byte{}
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, nil, fmt.Errorf("读取 tar 归档失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if strings.HasPrefix(clean, "/") || strings.Contains(clean, "..") {
			continue
		}
		// Strip top-level directory (e.g. "metowolf-vCards-abc1234/data/...").
		top, rel, ok := strings.Cut(clean, "/")
		if !ok {
			continue
		}
		if rev == "" {
			if idx := strings.LastIndex(top, "-"); idx >= 0 && len(top)-idx-1 >= 7 {
				rev = top[idx+1:]
				if len(rev) > 7 {
					rev = rev[:7]
				}
			}
		}
		parts := strings.Split(rel, "/")
		if len(parts) != 3 || parts[0] != "data" {
			continue
		}
		ext := strings.ToLower(path.Ext(parts[2]))
		if ext != ".yaml" && ext != ".png" {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxEntryBytes+1))
		if err != nil {
			return "", nil, nil, err
		}
		if len(data) > maxEntryBytes {
			continue
		}
		totalBytes += int64(len(data))
		if totalBytes > maxTotalBytes {
			return "", nil, nil, errors.New("压缩包解压体积超过安全限制")
		}
		stem := strings.TrimSuffix(rel, path.Ext(rel))
		if ext == ".yaml" {
			yamls[stem] = data
		} else {
			pngs[stem] = data
		}
	}

	logoData = make(map[string][]byte)
	orgs = make([]Org, 0, len(yamls))
	for stem, raw := range yamls {
		category := path.Base(path.Dir(stem))
		o, err := parseVCardYAML(category, raw)
		if err != nil {
			continue // skip malformed upstream entries rather than failing whole sync
		}
		if o.Numbers == nil {
			o.Numbers = []store.YellowNumber{}
		}
		if rawPNG, ok := pngs[stem]; ok {
			if shrunk, err := shrinkPNGBytes(rawPNG, syncLogoSize); err == nil {
				sum := sha256.Sum256(shrunk)
				name := hex.EncodeToString(sum[:8]) + ".png"
				o.Logo = name
				logoData[name] = shrunk
			}
		}
		orgs = append(orgs, o)
	}
	sort.Slice(orgs, func(i, j int) bool {
		if orgs[i].Category != orgs[j].Category {
			return orgs[i].Category < orgs[j].Category
		}
		return orgs[i].Name < orgs[j].Name
	})
	return rev, orgs, logoData, nil
}

func parseVCardYAML(category string, raw []byte) (Org, error) {
	o := Org{Category: category}
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := sc.Text()
		text := strings.TrimSpace(line)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		switch {
		case indent == 2:
			key, value, _ := strings.Cut(text, ":")
			section = key
			if key == "organization" {
				o.Name = unquoteYAML(value)
			}
		case section != "cellPhone":
		case strings.HasPrefix(text, "- "):
			item := strings.TrimPrefix(text, "- ")
			if v, ok := strings.CutPrefix(item, "number:"); ok {
				item = v
			}
			num := unquoteYAML(item)
			if num != "" {
				o.Numbers = append(o.Numbers, store.YellowNumber{Number: num})
			}
		case strings.HasPrefix(text, "label:") && len(o.Numbers) > 0:
			o.Numbers[len(o.Numbers)-1].Label = unquoteYAML(strings.TrimPrefix(text, "label:"))
		}
	}
	if o.Name == "" {
		return o, errors.New("missing organization name")
	}
	return o, sc.Err()
}

func unquoteYAML(s string) string {
	return strings.Trim(strings.TrimSpace(s), `"'`)
}

func shrinkPNGBytes(raw []byte, size int) ([]byte, error) {
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, shrinkImage(img, size)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func shrinkImage(img image.Image, size int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= size && h <= size {
		return img
	}
	dw, dh := size, h*size/w
	if h > w {
		dw, dh = w*size/h, size
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0, y1 := b.Min.Y+y*h/dh, b.Min.Y+(y+1)*h/dh
		for x := 0; x < dw; x++ {
			x0, x1 := b.Min.X+x*w/dw, b.Min.X+(x+1)*w/dw
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := img.At(sx, sy).RGBA()
					r, g, bl, a, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca), n+1
				}
			}
			if n == 0 {
				continue
			}
			dst.Set(x, y, color.RGBA64{uint16(r / n), uint16(g / n), uint16(bl / n), uint16(a / n)})
		}
	}
	return dst
}

func diffOrgs(prev, next []Org) (added, updated int) {
	byName := make(map[string]Org, len(prev))
	for _, o := range prev {
		byName[o.Name] = o
	}
	for _, o := range next {
		old, ok := byName[o.Name]
		if !ok {
			added++
			continue
		}
		if old.Category != o.Category || old.Logo != o.Logo || !reflect.DeepEqual(old.Numbers, o.Numbers) {
			updated++
		}
	}
	return added, updated
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
