package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

// ---- notices ----
//
// The server can say when something wants attention: a print ending or
// pausing, a roll that will not last the print just started, a roll come
// due for drying, a filament unit grown damp. Each goes as one small web
// request to the address in the settings. Nothing is sent without one.

// noticeRequest builds the request for one notice. Discord and Slack
// webhooks take JSON; anything else is sent the way ntfy takes it, the
// text as the body and the title in a header.
func noticeRequest(url, title, text string) (*http.Request, error) {
	switch {
	case strings.Contains(url, "discord.com/api/webhooks") || strings.Contains(url, "discordapp.com/api/webhooks"):
		b, _ := json.Marshal(map[string]string{"content": "**" + title + "**\n" + text})
		req, err := http.NewRequest("POST", url, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	case strings.Contains(url, "hooks.slack.com/"):
		b, _ := json.Marshal(map[string]string{"text": "*" + title + "*\n" + text})
		req, err := http.NewRequest("POST", url, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, err
	}
	req, err := http.NewRequest("POST", url, strings.NewReader(text))
	if err == nil {
		req.Header.Set("Title", title)
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	}
	return req, err
}

// sendNotice sends one notice now and reports how it went.
func (s *Server) sendNotice(title, text string) error {
	st, err := s.store.Settings()
	if err != nil {
		return err
	}
	if st.NotifyURL == "" {
		return fmt.Errorf("no address for notices is set")
	}
	req, err := noticeRequest(st.NotifyURL, title, text)
	if err != nil {
		return fmt.Errorf("the address for notices is not a web address")
	}
	client := http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		// The address may carry a secret: keep it out of what is shown.
		return fmt.Errorf("the notice could not be sent: %s", strings.ReplaceAll(err.Error(), st.NotifyURL, "the address"))
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("the notice was refused: %s", resp.Status)
	}
	return nil
}

// notify sends a notice in the background, if an address is set.
func (s *Server) notify(title, text string) {
	go func() {
		if st, err := s.store.Settings(); err != nil || st.NotifyURL == "" {
			return
		}
		if err := s.sendNotice(title, text); err != nil {
			log.Printf("notice %q: %v", title, err)
		}
	}()
}

func (s *Server) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	if err := s.sendNotice("Filament inventory", "This is a test notice."); err != nil {
		fail(w, http.StatusBadGateway, "%v", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- a print ending ----

func (s *Server) notifyPrintEnded(job *printJob, percent int) {
	title, text := "Print finished", job.Name
	if percent < 100 {
		title, text = "Print stopped", fmt.Sprintf("%s stopped at %d%%", job.Name, percent)
	}
	prints, err := s.store.Prints()
	if err == nil && len(prints) > 0 && prints[0].Name == job.Name && prints[0].Grams > 0 {
		text += fmt.Sprintf(" · %d g of filament", prints[0].Grams)
		if c := prints[0].CostCents; c != nil && *c > 0 {
			text += fmt.Sprintf(" (%d.%02d)", *c/100, *c%100)
		}
	}
	s.notify(title, text)
}

// ---- will the loaded rolls last? ----

// planned finds the filament a job is set to use, by project filament:
// from an uploaded sliced file of the same name, else from the file of
// that name on the printer's storage, else from MakerWorld.
func (s *Server) planned(job *printJob) []SliceFilament {
	if sl, err := s.store.SliceNamed(job.Name); err == nil && sl != nil {
		if pl := slicePlate(sl.Plates, job.Plate); pl != nil {
			return pl.Filaments
		}
	}
	if files, err := s.printerList("/"); err == nil {
		for _, f := range files {
			name := strings.ToLower(f.Name)
			if f.Dir || !strings.HasSuffix(name, ".3mf") {
				continue
			}
			if base := strings.TrimSuffix(strings.TrimSuffix(name, ".3mf"), ".gcode"); base != strings.ToLower(job.Name) {
				continue
			}
			if p, err := s.printerProject("/"+f.Name, fmt.Sprintf("%d-%s", f.Size, f.At)); err == nil {
				if pl := slicePlate(p.plates, job.Plate); pl != nil {
					return pl.Filaments
				}
			}
			break
		}
	}
	// figures is asked with a name no uploaded file has, so that it goes
	// straight to MakerWorld; with no mapping it gives one use per filament.
	uses, source, _ := s.figures(&printJob{Name: "\x00", DesignID: job.DesignID, ProfileID: job.ProfileID, Plate: job.Plate}, 100)
	if source != "makerworld" {
		return nil
	}
	var fils []SliceFilament
	for i, u := range uses {
		fils = append(fils, SliceFilament{Slot: i + 1, Type: u.Filament, ColorHex: u.ColorHex, UsedG: float64(u.Grams)})
	}
	return fils
}

// runShort lists the loaded rolls that a job just started will use up
// before it ends, one line each. Another loaded roll of the same filament
// counts towards it, since the printer can carry on from that one.
func (s *Server) runShort(job *printJob) ([]string, error) {
	fils := s.planned(job)
	if len(fils) == 0 {
		return nil, nil
	}
	loaded, err := s.store.Spools(`WHERE p.archived = 0 AND p.in_printer = 1`)
	if err != nil {
		return nil, err
	}
	need := map[int64]int{} // roll -> grams asked of it
	slot := map[int64]string{}
	for _, u := range jobUses(fils, job.Mapping, job.Slots, 100) {
		if u.Slot == "" || u.Grams <= 0 {
			continue
		}
		for i := range loaded {
			sp := &loaded[i]
			if (!blankUID(u.uid) && strings.EqualFold(sp.TrayUID, u.uid)) || (blankUID(u.uid) && sp.PrinterSlot == u.Slot) {
				need[sp.ID] += u.Grams
				slot[sp.ID] = u.Slot
				break
			}
		}
	}
	var out []string
	for i := range loaded {
		sp := &loaded[i]
		g := need[sp.ID]
		if g == 0 || sp.RemainingG == nil || *sp.RemainingG >= g {
			continue
		}
		have, spare := *sp.RemainingG, 0
		for j := range loaded {
			o := &loaded[j]
			if o.ID != sp.ID && need[o.ID] == 0 && sameFilament(sp, o) && o.RemainingG != nil {
				spare += *o.RemainingG
			}
		}
		if have+spare >= g {
			continue
		}
		line := fmt.Sprintf("%s %s in %s: needs %d g, has %d g", sp.Detail, sp.ColorName, slot[sp.ID], g, have)
		if spare > 0 {
			line += fmt.Sprintf(" and %d g on another loaded roll", spare)
		}
		out = append(out, strings.TrimSpace(line))
	}
	sort.Strings(out)
	return out, nil
}

// checkJob looks at a job that has just started and, when a roll will not
// last it, says so on the pages and in a notice.
func (s *Server) checkJob(job *printJob) {
	short, err := s.runShort(job)
	if err != nil {
		log.Printf("print %q: checking the loaded rolls: %v", job.Name, err)
		return
	}
	s.printer.mu.Lock()
	if s.printer.job != nil && s.printer.job.JobID == job.JobID {
		s.printer.job.Short = short
	}
	s.printer.mu.Unlock()
	if len(short) > 0 {
		s.notify("Filament will run out", job.Name+"\n"+strings.Join(short, "\n"))
	}
}

// ---- damp filament units ----

// zoneLabel names a climate zone for a person.
func zoneLabel(z PrinterZone) string {
	if len(z.Slots) == 0 {
		return "A filament unit"
	}
	unit, _, split := strings.Cut(z.Slots[0], " / Slot ")
	if !split {
		return strings.Join(z.Slots, ", ")
	}
	var nums []string
	for _, sl := range z.Slots {
		_, n, _ := strings.Cut(sl, " / Slot ")
		nums = append(nums, n)
	}
	if len(nums) == 1 {
		return unit + " slot " + nums[0]
	}
	return unit + " slots " + strings.Join(nums, ", ")
}

// markDamp flags the zones at or above the level set for changing the
// desiccant.
func markDamp(zones []PrinterZone, limit int) {
	for i := range zones {
		zones[i].Damp = limit > 0 && zones[i].HumidityPct != nil && !zones[i].Drying && *zones[i].HumidityPct >= float64(limit)
	}
}

// checkDamp sends a notice when a zone climbs to the level, once, until
// it has fallen clear of it again.
func (s *Server) checkDamp(zones []PrinterZone) {
	st, err := s.store.Settings()
	if err != nil || st.AmsHumidPct <= 0 {
		return
	}
	s.dampMu.Lock()
	defer s.dampMu.Unlock()
	first := s.dampSaid == nil
	if first {
		s.dampSaid = map[string]bool{}
	}
	for _, z := range zones {
		if z.HumidityPct == nil || z.Drying {
			continue
		}
		key, h := strings.Join(z.Slots, "|"), *z.HumidityPct
		switch {
		case h >= float64(st.AmsHumidPct) && !s.dampSaid[key]:
			s.dampSaid[key] = true
			if !first { // nothing new about one that was damp before this server started
				s.notify("Filament unit is damp", fmt.Sprintf("%s is at %.0f%% humidity. Time to change or dry the desiccant.", zoneLabel(z), h))
			}
		case h < float64(st.AmsHumidPct)-3:
			delete(s.dampSaid, key)
		}
	}
}
