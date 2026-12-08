package resolve

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/zab1996/clyde-instant/internal/fsutil"
)

// Pins are releases the owner chose for a title. A pinned release goes to
// the front of the ranking, so every Version that keeps it tries it first;
// when it does not play, the next ones are tried as usual.
type Pins struct {
	path string
	mu   sync.Mutex
	m    map[string]string // TitleKey -> release name
}

// LoadPins reads the pins file; a missing one is empty.
func LoadPins(path string) (*Pins, error) {
	p := &Pins{path: path, m: map[string]string{}}
	if err := fsutil.ReadJSON(path, &p.m); err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	return p, nil
}

// TitleKey names a film or an episode.
func TitleKey(m Movie) string {
	return fmt.Sprintf("%s|%d|%d", m.IMDbID, m.Season, m.Episode)
}

// Get is the release pinned for a title, "" for none.
func (p *Pins) Get(key string) string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.m[key]
}

// Set pins a release to a title; an empty release unpins it.
func (p *Pins) Set(key, release string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if release == "" {
		delete(p.m, key)
	} else {
		p.m[key] = release
	}
	return fsutil.WriteJSON(p.path, p.m)
}

// first moves the pinned release, when it is among the options, to the front.
func first(options []*option, pinned string) ([]*option, bool) {
	i := slices.IndexFunc(options, func(o *option) bool { return o.named(pinned) })
	if i <= 0 {
		return options, i == 0
	}
	o := options[i]
	return append([]*option{o}, slices.Delete(options, i, i+1)...), true
}
