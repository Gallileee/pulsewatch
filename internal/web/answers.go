package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
)

// answersKept is a bound on the answers kept at once: the page, its live part and the JSON, plain
// and gzipped, and the live part since the versions that open pages have (mostly the same one).
const answersKept = 16

// kept is what is made once and used again: whole answers for as long as they'd come out the same,
// and the cards of the targets that weren't checked since. Every check makes all open pages ask at
// the same moment, and changes one card.
type kept struct {
	mu        sync.Mutex // held while making an answer, so whoever wants the same one waits for it
	at        moment
	answers   map[answerKey][]byte
	era       string // of the histories and the cards
	histories map[string]keptHistory
	cards     map[string]keptCard
	version   uint64 // of the card made last; it only grows
}

// moment is all that the answers depend on. The page shows times to the second.
type moment struct {
	era      string // the config
	revision uint64 // the store
	second   int64
}

type answerKey struct {
	name, since string
	gzip        bool
}

type keptHistory struct {
	revision uint64
	hour     int64
	history  *History
}

type keptCard struct {
	view    TargetView
	version uint64
	html    template.HTML
}

// answer is the named template, or the JSON if name is "status". since is the Version that the
// client's page has: its live part then holds only the cards made after it.
func (s *Server) answer(name, since string, gzip bool) ([]byte, error) {
	s.kept.mu.Lock()
	defer s.kept.mu.Unlock()
	c := s.current()
	key := answerKey{name, since, gzip}
	if s.kept.at != c.moment || len(s.kept.answers) >= answersKept {
		s.kept.at, s.kept.answers = c.moment, map[answerKey][]byte{}
	}
	if body, ok := s.kept.answers[key]; ok {
		return body, nil
	}
	body, err := s.render(name, c.era, since, s.build(c))
	if err != nil {
		return nil, err
	}
	if gzip {
		body = gzipped(body)
	}
	s.kept.answers[key] = body
	return body, nil
}

func (s *Server) render(name, era, since string, page Page) ([]byte, error) {
	if name == "status" {
		data, err := json.MarshalIndent(page, "", "  ")
		return append(data, '\n'), err
	}
	if err := s.addCards(&page, era, since); err != nil {
		return nil, err
	}
	var body bytes.Buffer
	err := s.tmpl.ExecuteTemplate(&body, name, page)
	return body.Bytes(), err
}

// current is the config, the time and the store's revision, for one page.
type current struct {
	moment
	title   string
	targets []config.Target
	windows []config.Maintenance
	now     time.Time
}

func (s *Server) current() current {
	c := current{now: s.Clock.Now()}
	c.second, c.revision = c.now.Unix(), s.Store.Revision()
	s.mu.RLock()
	defer s.mu.RUnlock()
	c.era, c.title, c.targets, c.windows = s.era, s.Title, s.Targets, s.Maintenance
	return c
}

// build is Build with the histories kept from before. Hold kept.mu.
func (s *Server) build(c current) Page {
	if s.kept.histories == nil || s.kept.era != c.era {
		s.kept.era, s.kept.histories, s.kept.cards = c.era, map[string]keptHistory{}, map[string]keptCard{}
	}
	hour := c.now.Unix() / 3600
	page := build(c.title, c.targets, c.windows, s.Store, c.now, func(id string) *History {
		h, revision := s.kept.histories[id], s.Store.TargetRevision(id)
		if h.history == nil || h.revision != revision || h.hour != hour {
			h = keptHistory{revision, hour, historyOf(s.Store, id, c.now)}
			s.kept.histories[id] = h
		}
		return h.history
	})
	if s.Cluster != nil {
		page.addCluster(s.Cluster, c.now)
	}
	return page
}

// addCards sets the page's cards and its version. A card that a page of version since has already
// is only a mark. Hold kept.mu.
func (s *Server) addCards(p *Page, era, since string) error {
	from, has := strings.CutPrefix(since, era+"-")
	known, err := strconv.ParseUint(from, 10, 64)
	has = has && err == nil
	for _, view := range p.Targets {
		card, ok := s.kept.cards[view.ID]
		if !ok || card.view != view {
			var html bytes.Buffer
			if err := s.tmpl.ExecuteTemplate(&html, "card", view); err != nil {
				return err
			}
			s.kept.version++
			card = keptCard{view, s.kept.version, template.HTML(html.String())}
			s.kept.cards[view.ID] = card
		}
		if has && card.version <= known {
			card.html = template.HTML(`<i data-same="` + template.HTMLEscapeString(view.ID) + `"></i>`)
		}
		p.Cards = append(p.Cards, card.html)
	}
	p.Version = fmt.Sprintf("%s-%d", era, s.kept.version)
	return nil
}
