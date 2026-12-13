package phonebook

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chenpinetree/SimCallHub/internal/agent/store"
)

func makeTarball(t *testing.T, root string, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for rel, data := range files {
		hdr := &tar.Header{
			Name:     root + "/" + rel,
			Mode:     0o644,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makePNG(t *testing.T, size int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.Set(x, y, color.NRGBA{R: 10, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSyncFromURLAndMergePreservesEdits(t *testing.T) {
	pngBytes := makePNG(t, 200)
	tb1 := makeTarball(t, "metowolf-vCards-1234567abcdef", map[string][]byte{
		"data/银行/测试银行.yaml": []byte("basic:\n  organization: 测试银行\n  cellPhone:\n    - 95599\n    - number: 400-888-9999\n      label: 客服热线\n"),
		"data/银行/测试银行.png":  pngBytes,
		"data/快递/测试快递.yaml": []byte("basic:\n  organization: 测试快递\n  cellPhone:\n    - 95338\n"),
	})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(tb1)
	}))
	defer ts.Close()

	dir := t.TempDir()
	res, err := syncFromURL(context.Background(), dir, ts.URL)
	if err != nil {
		t.Fatalf("syncFromURL: %v", err)
	}
	if res.Total != 2 || res.Logos != 1 || res.Source != "https://github.com/metowolf/vCards@1234567" {
		t.Fatalf("unexpected sync result: %+v", res)
	}

	base := LoadBase(dir)
	if len(base.Orgs) != 2 {
		t.Fatalf("expected 2 orgs, got %d", len(base.Orgs))
	}
	var logoName string
	for _, o := range base.Orgs {
		if o.Name == "测试银行" {
			logoName = o.Logo
		}
	}
	if logoName == "" {
		t.Fatal("expected logo for 测试银行")
	}
	book := &Book{DataDir: dir}
	if _, err := book.ReadLogo(logoName); err != nil {
		t.Fatalf("ReadLogo failed: %v", err)
	}

	// Ensure user edits (override + hide + own) survive mergeWithBase.
	edits := []store.YellowOrg{
		{ID: 1, Builtin: "测试银行", Name: "我的测试银行", Category: "常用", Numbers: []store.YellowNumber{{Number: "12345"}}},
		{ID: 2, Builtin: "测试快递", Hidden: true},
		{ID: 3, Name: "自建机构", Category: "自定义", Numbers: []store.YellowNumber{{Number: "88888"}}},
	}
	merged := mergeWithBase(base, edits)
	if len(merged.Hidden) != 1 || merged.Hidden[0].Name != "测试快递" {
		t.Fatalf("expected hidden org preserved, got %+v", merged.Hidden)
	}
	if e, ok := merged.lookup("12345"); !ok || e.Name != "我的测试银行" {
		t.Fatalf("expected user override to win, got %+v %v", e, ok)
	}
	if e, ok := merged.lookup("88888"); !ok || e.Name != "自建机构" {
		t.Fatalf("expected custom org preserved, got %+v %v", e, ok)
	}
}
