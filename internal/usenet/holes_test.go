package usenet

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// holed serves a file of n articles of size each, with the given ones gone.
func holed(t *testing.T, n, size int, gone ...int) (*SegFile, *fakeSource, []byte) {
	t.Helper()
	data := randomData(n * size)
	sizes := make([]int, n)
	for i := range sizes {
		sizes[i] = size
	}
	src, segs := newFake("Movie.mkv", data, sizes)
	for _, i := range gone {
		src.missing[segs[i].ID] = true
	}
	sf, err := OpenSegFile(context.Background(), src, "Movie.mkv", segs)
	if err != nil {
		t.Fatal(err)
	}
	return sf, src, data
}

func TestMissingArticlePlaysAsZeros(t *testing.T) {
	sf, _, data := holed(t, 10, 1000, 4)
	if _, err := sf.ReadAt(make([]byte, 3000), 3000); !errors.Is(err, ErrMissing) {
		t.Fatalf("without the allowance a missing article must fail: %v", err)
	}
	play("Movie", []*SegFile{sf})
	got := make([]byte, 3000)
	if _, err := sf.ReadAt(got, 3000); err != nil {
		t.Fatal(err)
	}
	want := append(append(append([]byte{}, data[3000:4000]...), make([]byte, 1000)...), data[5000:6000]...)
	if !bytes.Equal(got, want) {
		t.Error("the gap must be zeros exactly between the articles around it")
	}
	if err := sf.Check(context.Background(), 9); !errors.Is(err, ErrMissing) {
		t.Errorf("the health check must still see the missing article: %v", err)
	}
}

func TestMissingArticlesPastTheLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		gone []int
		read int // article read
	}{
		"two in a row":         {[]int{4, 5}, 4},
		"the last article":     {[]int{9}, 9},
		"a third gap close by": {[]int{2, 4, 6}, 6},
	} {
		t.Run(name, func(t *testing.T) {
			sf, _, _ := holed(t, 10, 1000, tc.gone...)
			play("Movie", []*SegFile{sf})
			for _, i := range tc.gone {
				if i != tc.read {
					_, _ = sf.ReadAt(make([]byte, 10), int64(i*1000)) // spend the allowance
				}
			}
			if _, err := sf.ReadAt(make([]byte, 10), int64(tc.read*1000)); !errors.Is(err, ErrMissing) {
				t.Errorf("got %v, want the missing article's error", err)
			}
		})
	}
}

// A part that cannot be read fails before the answer starts, so the caller
// can still move to another copy.
func TestServerFailsBeforeTheAnswer(t *testing.T) {
	sf, _, _ := holed(t, 10, 1000, 4, 5)
	s := &Server{media: map[string]*Media{}}
	s.media["id"] = &Media{Name: "Movie.mkv", Size: sf.Size(), ReaderAt: sf}
	for rng, want := range map[string]int{"bytes=0-": 206, "bytes=4500-": 502, "": 200} {
		req := httptest.NewRequest(http.MethodGet, "/id/Movie.mkv", nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%q: HTTP %d, want %d", rng, rec.Code, want)
		}
	}
	if got := rangeStart("bytes=123-456"); got != 123 {
		t.Errorf("rangeStart = %d", got)
	}
}
