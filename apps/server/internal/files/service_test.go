package files

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"strings"
	"testing"

	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

var ctx = context.Background()

func pngPayload(t *testing.T) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	if err := png.Encode(buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func TestSanitizeName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"../tiny.png", "tiny.png"},
		{"/etc/passwd", "passwd"},
		{"a/../../b/C.png", "C.png"},
		{"", "file"},
		{"   ", "file"},
		{"/", "file"},
		{".", "file"},
	}
	for _, c := range cases {
		if got := sanitizeName(c.in); got != c.want {
			t.Errorf("sanitizeName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := strings.Repeat("a", 300)
	if got := sanitizeName(long); len(got) != maxNameLen {
		t.Errorf("long name length = %d, want %d", len(got), maxNameLen)
	}
}

func TestStoreKindAndToProto(t *testing.T) {
	if storeKind(rpc.MediaKind_MEDIA_KIND_PHOTO) != store.FileKindPhoto {
		t.Fatal("photo kind maps wrong")
	}
	if storeKind(rpc.MediaKind_MEDIA_KIND_FILE) != store.FileKindFile {
		t.Fatal("file kind maps wrong")
	}
	if storeKind(rpc.MediaKind(-1)) != store.FileKindFile {
		t.Fatal("unknown kind should default to file")
	}

	w := int32(2)
	row := &store.FileRow{
		ID: "row-id", OwnerID: "owner", Kind: store.FileKindPhoto,
		Name: "a.png", MIME: "image/png", Size: 10, SHA256: "sha", Width: &w,
	}
	p := ToProto(row)
	if p.Id != "row-id" || p.Name != "a.png" || p.Mime != "image/png" || p.Size != 10 || p.Sha256 != "sha" {
		t.Fatalf("ToProto base fields: %+v", p)
	}
	if p.Kind != rpc.MediaKind_MEDIA_KIND_PHOTO || p.Width == nil || *p.Width != 2 || p.Height != nil {
		t.Fatalf("ToProto photo fields: %+v", p)
	}

	fileRow := &store.FileRow{ID: "f", Kind: store.FileKindFile}
	if fp := ToProto(fileRow); fp.Kind != rpc.MediaKind_MEDIA_KIND_FILE {
		t.Fatalf("ToProto file kind = %v", fp.Kind)
	}
}

func TestImageDimensions(t *testing.T) {
	w, h, ok := imageDimensions(pngPayload(t))
	if !ok || w != 1 || h != 1 {
		t.Fatalf("imageDimensions(png) = %d,%d,%v want 1,1,true", w, h, ok)
	}
	if _, _, ok := imageDimensions([]byte("not an image")); ok {
		t.Fatal("imageDimensions(garbage) should fail")
	}
}

// TestUploadValidatesBeforeStorage pins the input guards: they must reject
// bad sizes before any reader is consumed or storage/DB is touched (nil deps
// here would panic were that not the case).
func TestUploadValidatesBeforeStorage(t *testing.T) {
	s := New(nil, nil, nil, 10<<20)

	for _, size := range []int64{0, -1, 30 << 20} {
		if _, err := s.Upload(ctx, "u", UploadInput{Name: "x", Size: size, Body: strings.NewReader("x")}); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("size %d upload err = %v, want ErrTooLarge", size, err)
		}
	}
}
