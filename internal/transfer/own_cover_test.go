package transfer

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"testing"
)

// What couldn't be read isn't taken for an album without a cover, nor is half of
// a picture taken for one.
func TestOwnCoverThatIsCutShort(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 200, 200)), nil); err != nil {
		t.Fatal(err)
	}
	pic := bytes.Clone(b.Bytes())
	b.Reset()
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 310, 200)), nil); err != nil {
		t.Fatal(err)
	}
	wide := bytes.Clone(b.Bytes())
	at := func(sent []byte, size int, fails error) SongAt {
		return SongAt{Dir: "Show/OST/A", List: func(context.Context, string) ([]NearFile, error) {
			return []NearFile{
				{Name: "1.txt", Size: 9},
				{Name: "cover.jpg", Size: int64(size), Open: func(context.Context, int64) (io.ReadCloser, error) {
					return io.NopCloser(bytes.NewReader(sent)), fails
				}},
			}, nil
		}}
	}
	for name, c := range map[string]struct {
		at        SongAt
		has, told bool
	}{
		"whole":              {at(pic, len(pic), nil), true, false},
		"of unknown size":    {at(pic, 0, nil), true, false},
		"half of it":         {at(pic[:len(pic)/2], len(pic), nil), false, true},
		"nothing of it":      {at(nil, len(pic), nil), false, true},
		"it can't be opened": {at(pic, len(pic), errors.New("no network")), false, true},
		"no picture":         {at([]byte("text"), 4, nil), false, false},
		"a huge one":         {at(pic, 100<<20, nil), false, false},
	} {
		got, err := OwnCover(t.Context(), c.at)
		if (got != nil) != c.has || (err != nil) != c.told {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
		var c2 SongCovers
		if sure, _ := c2.Find(t.Context(), c.at, func([]byte) {}); sure == c.told {
			t.Errorf("%s: sure %v", name, sure)
		}
	}

	// The photo of a box is the cover on the screen, if its name says so. A
	// player doesn't get it.
	box := at(wide, len(wide), nil)
	if got, err := OwnCover(t.Context(), box); !bytes.Equal(got, wide) || err != nil {
		t.Errorf("a wide one: %d bytes, %v", len(got), err)
	}
	var c SongCovers
	if sure, err := c.Find(t.Context(), box, func([]byte) { t.Error("a player gets a wide one") }); !sure || err != nil {
		t.Errorf("sure %v, %v", sure, err)
	}
	list := box.List
	box.List = func(ctx context.Context, dir string) ([]NearFile, error) {
		files, err := list(ctx, dir)
		files[1].Name = "Booklet 01.jpg"
		return files, err
	}
	if got, err := OwnCover(t.Context(), box); got != nil || err != nil {
		t.Errorf("two pages of a booklet: %d bytes, %v", len(got), err)
	}

	// It is read once, and one close by that is a front comes first.
	reads := 0
	box.List = func(ctx context.Context, dir string) ([]NearFile, error) {
		file := func(name string, data []byte) NearFile {
			return NearFile{Name: name, Size: int64(len(data)), Open: func(context.Context, int64) (io.ReadCloser, error) {
				reads++
				return io.NopCloser(bytes.NewReader(data)), nil
			}}
		}
		if dir != "Show/OST/A" {
			return []NearFile{file("Front.jpg", pic)}, nil
		}
		return []NearFile{file("1.mp3", nil), file("cover.jpg", wide), {Name: "Scans", Dir: true}}, nil
	}
	if got, err := OwnCover(t.Context(), box); !bytes.Equal(got, pic) || err != nil || reads != 2 {
		t.Errorf("with scans: %d bytes after %d reads, %v", len(got), reads, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := OwnCover(ctx, at(nil, 10, nil)); !errors.Is(err, context.Canceled) {
		t.Errorf("given up: %v", err)
	}
}
