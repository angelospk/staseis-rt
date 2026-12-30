package alerts

import (
	"regexp"
	"strings"
	"time"
)

const DisruptionFreshness = 20 * time.Minute

var disruptionTitle = regexp.MustCompile(`τροποποι|εκτροπ|διακοπ|καταργησ|αναστολ|μεταφορα\s+(της\s+)?στασ|κλεισιμο|παρακαμψ|αλλαγ[ηε][σς]?\s+(τη[σς]\s+)?διαδρομ|μετακινησ`)

// Metro lines 1–3 share their numbers with trolleys. The catalogue alone
// cannot disambiguate them. Keep uncertain titles in the general feed only.
func disruptionForLines(item Item) bool {
	title := accents.Replace(strings.ToLower(item.Title))
	if len(item.Lines) == 0 || !disruptionTitle.MatchString(title) {
		return false
	}
	for _, id := range item.Lines {
		switch id {
		case "oasa:1", "oasa:2", "oasa:3":
			return strings.Contains(title, "τρολει") && !strings.Contains(title, "μετρο") && !strings.Contains(title, "ησαπ")
		}
	}
	return true
}

// Disruptions is the subset of the latest OASA feed that can trigger a push.
// FetchedAt is zero before the first successful OASA poll.
type Disruptions struct {
	FetchedAt int64  `json:"fetched_at"`
	Notices   []Item `json:"notices"`
}

// LineDisruptions requires a recent official notice, explicit line IDs and
// article dates overlapping today or tomorrow in Athens.
func (p *Poller) LineDisruptions(now time.Time) Disruptions {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := Disruptions{Notices: []Item{}}
	if p.oasaUpdated.IsZero() {
		return out
	}
	out.FetchedAt = p.oasaUpdated.Unix()
	if now.Before(p.oasaUpdated) || now.Sub(p.oasaUpdated) >= DisruptionFreshness {
		return out
	}

	day := now.In(athens)
	today, tomorrow := day.Format(time.DateOnly), day.AddDate(0, 0, 1).Format(time.DateOnly)
	for _, item := range p.oasaCurrent {
		age := now.Sub(time.Unix(item.Published, 0))
		if age < 0 || age > 48*time.Hour || item.From == nil || item.Until == nil ||
			*item.From > *item.Until || *item.From > tomorrow || *item.Until < today ||
			!disruptionForLines(item) {
			continue
		}
		out.Notices = append(out.Notices, item)
	}
	return out
}
