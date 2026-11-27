package engine

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yeisme/clavis/pkg/core/i18n"
)

func evaluateSystemUtility(trimmed string, now time.Time) []OmniboxItem {
	lower := strings.ToLower(trimmed)

	// 1. Inline Diff: `diff <a> || <b>`
	if strings.HasPrefix(lower, "diff ") {
		body := strings.TrimSpace(trimmed[len("diff "):])
		if a, b, ok := strings.Cut(body, "||"); ok {
			d, fits := DiffText(strings.TrimSpace(a), strings.TrimSpace(b))
			if !fits {
				return []OmniboxItem{{
					ID:           "utility:diff:large",
					Title:        "Diff too large",
					Subtitle:     "exceeds interactive diff matrix",
					Icon:         "chevron.left.forwardslash.chevron.right",
					Kind:         ItemUtility,
					UtilityValue: "",
					Score:        1280,
				}}
			}
			var rendered strings.Builder
			for _, sp := range d.Spans {
				switch sp.Op {
				case DiffDelete:
					rendered.WriteString("[-")
					rendered.WriteString(sp.Text)
					rendered.WriteString("]")
				case DiffInsert:
					rendered.WriteString("[+")
					rendered.WriteString(sp.Text)
					rendered.WriteString("]")
				default:
					rendered.WriteString(sp.Text)
				}
			}
			outStr := rendered.String()
			title := fmt.Sprintf("Similarity %.0f%% (-%d / +%d)", d.Similarity*100, d.Deleted, d.Inserted)
			return []OmniboxItem{{
				ID:           "utility:diff",
				Title:        title,
				Subtitle:     outStr,
				KeyHint:      i18n.T("common.copy"),
				Icon:         "chevron.left.forwardslash.chevron.right",
				Kind:         ItemUtility,
				UtilityValue: outStr,
				Score:        1300,
			}}
		}
	}

	// 2. WCAG Contrast: `contrast <hex1> <hex2>`
	if strings.HasPrefix(lower, "contrast ") {
		fields := strings.Fields(trimmed[len("contrast "):])
		if len(fields) == 2 {
			r1, g1, b1, ok1 := ParseHexColor(fields[0])
			r2, g2, b2, ok2 := ParseHexColor(fields[1])
			if ok1 && ok2 {
				ratio := ContrastRatio(r1, g1, b1, r2, g2, b2)
				grade := WCAGGrade(ratio)
				ratioStr := fmt.Sprintf("%.2f:1", ratio)
				return []OmniboxItem{{
					ID:           "utility:contrast",
					Title:        fmt.Sprintf("%s · WCAG %s", ratioStr, grade),
					Subtitle:     fmt.Sprintf("#%02X%02X%02X vs #%02X%02X%02X", r1, g1, b1, r2, g2, b2),
					KeyHint:      i18n.T("common.copy"),
					Icon:         "eyedropper",
					Kind:         ItemUtility,
					UtilityValue: ratioStr + " (" + grade + ")",
					Score:        1300,
				}}
			}
		}
	}

	// 3. Cron next 5 runs & explanation: `cron <min> <hr> <dom> <mon> <dow>`
	if strings.HasPrefix(lower, "cron ") {
		expr := strings.TrimSpace(trimmed[len("cron "):])
		if runs, desc, err := NextCronRuns(expr, now, 5); err == nil && len(runs) > 0 {
			formatted := make([]string, len(runs))
			for i, t := range runs {
				formatted[i] = t.Format("2006-01-02 15:04")
			}
			summary := strings.Join(formatted, " · ")
			return []OmniboxItem{{
				ID:           "utility:cron",
				Title:        fmt.Sprintf("Next: %s (%s)", formatted[0], desc),
				Subtitle:     summary,
				KeyHint:      i18n.T("common.copy"),
				Icon:         "clock",
				Kind:         ItemUtility,
				UtilityValue: strings.Join(formatted, "\n"),
				Score:        1300,
			}}
		}
	}

	// 4. Local offline network interface IPs: `ip` or `net`
	if lower == "ip" || lower == "net" {
		if ips := listLocalInterfaceIPs(); len(ips) > 0 {
			out := make([]OmniboxItem, 0, len(ips))
			for i, entry := range ips {
				out = append(out, OmniboxItem{
					ID:           fmt.Sprintf("utility:ip:%d", i),
					Title:        entry.ip,
					Subtitle:     entry.iface + " (" + entry.family + ")",
					KeyHint:      i18n.T("common.copy"),
					Icon:         "network",
					Kind:         ItemUtility,
					UtilityValue: entry.ip,
					Score:        1300 - i,
				})
			}
			return out
		}
	}

	// 5. Offline QR code generation trigger: `qr <text>`
	if strings.HasPrefix(lower, "qr ") {
		payload := strings.TrimSpace(trimmed[len("qr "):])
		if payload != "" {
			return []OmniboxItem{{
				ID:           "utility:qr:" + payload,
				Title:        "QR: " + payload,
				Subtitle:     "Generate offline QR PNG & copy/pin",
				KeyHint:      "↵",
				Icon:         "qrcode",
				Kind:         ItemUtility,
				UtilityValue: payload,
				Score:        1300,
			}}
		}
	}

	// 6. Countdown Timer & Pomodoro: `timer <dur>` / `pomo [work] [break]`
	if strings.HasPrefix(lower, "timer ") {
		rawDur := strings.TrimSpace(trimmed[len("timer "):])
		if d, err := parseFriendlyDuration(rawDur); err == nil && d > 0 && d <= 24*time.Hour {
			return []OmniboxItem{{
				ID:           "utility:timer:" + d.String(),
				Title:        fmt.Sprintf("Timer %s", d),
				Subtitle:     "Start countdown timer with HUD alert",
				KeyHint:      "↵",
				Icon:         "timer",
				Kind:         ItemUtility,
				UtilityValue: d.String(),
				Score:        1300,
			}}
		}
	}
	if lower == "pomo" || strings.HasPrefix(lower, "pomo ") {
		workMin, breakMin := 25, 5
		if fields := strings.Fields(trimmed[len("pomo"):]); len(fields) >= 1 {
			if w, err := strconv.Atoi(fields[0]); err == nil && w > 0 && w <= 120 {
				workMin = w
			}
			if len(fields) >= 2 {
				if br, err := strconv.Atoi(fields[1]); err == nil && br > 0 && br <= 60 {
					breakMin = br
				}
			}
		}
		val := fmt.Sprintf("%dm/%dm", workMin, breakMin)
		return []OmniboxItem{{
			ID:           "utility:pomo:" + val,
			Title:        fmt.Sprintf("Pomodoro %d min work / %d min break", workMin, breakMin),
			Subtitle:     "Start focus timer session",
			KeyHint:      "↵",
			Icon:         "timer",
			Kind:         ItemUtility,
			UtilityValue: val,
			Score:        1300,
		}}
	}

	return nil
}

func parseFriendlyDuration(raw string) (time.Duration, error) {
	if d, err := time.ParseDuration(raw); err == nil {
		return d, nil
	}
	if mins, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && mins > 0 {
		return time.Duration(mins) * time.Minute, nil
	}
	return 0, fmt.Errorf("invalid duration %q", raw)
}

type localIPInfo struct {
	iface  string
	family string
	ip     string
}

func listLocalInterfaceIPs() []localIPInfo {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []localIPInfo
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			fam := "IPv6"
			if v4 := ip.To4(); v4 != nil {
				fam = "IPv4"
				ip = v4
			}
			out = append(out, localIPInfo{iface: ifc.Name, family: fam, ip: ip.String()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].family != out[j].family {
			return out[i].family < out[j].family
		}
		return out[i].iface < out[j].iface
	})
	return out
}

type cronMatcher struct {
	mins   [60]bool
	hours  [24]bool
	dom    [32]bool
	months [13]bool
	dow    [7]bool
}

func parseCronField(field string, minV, maxV int, dst []bool) error {
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("empty cron segment")
		}
		step := 1
		rangeExpr := part
		if r, sStr, hasStep := strings.Cut(part, "/"); hasStep {
			s, err := strconv.Atoi(sStr)
			if err != nil || s <= 0 {
				return fmt.Errorf("invalid step %q", part)
			}
			step = s
			rangeExpr = r
		}
		start, end := minV, maxV
		if rangeExpr != "*" {
			if aStr, bStr, hasDash := strings.Cut(rangeExpr, "-"); hasDash {
				a, err1 := strconv.Atoi(aStr)
				b, err2 := strconv.Atoi(bStr)
				if err1 != nil || err2 != nil || a < minV || b > maxV || a > b {
					return fmt.Errorf("invalid range %q", part)
				}
				start, end = a, b
			} else {
				v, err := strconv.Atoi(rangeExpr)
				if err != nil {
					return fmt.Errorf("invalid value %q", part)
				}
				if v == 7 && minV == 0 && maxV == 6 {
					v = 0
				}
				if v < minV || v > maxV {
					return fmt.Errorf("out of bounds value %q", part)
				}
				start = v
				if _, _, hasStep := strings.Cut(part, "/"); !hasStep {
					end = v
				}
			}
		}
		for v := start; v <= end; v += step {
			if v == 7 && minV == 0 && maxV == 6 {
				dst[0] = true
			} else {
				dst[v] = true
			}
		}
	}
	return nil
}

// NextCronRuns parses a 5-field cron expression and computes up to n upcoming fire times.
func NextCronRuns(expr string, from time.Time, n int) ([]time.Time, string, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, "", fmt.Errorf("cron expects 5 fields, got %d", len(fields))
	}
	if n <= 0 {
		n = 5
	}
	var m cronMatcher
	if err := parseCronField(fields[0], 0, 59, m.mins[:]); err != nil {
		return nil, "", err
	}
	if err := parseCronField(fields[1], 0, 23, m.hours[:]); err != nil {
		return nil, "", err
	}
	if err := parseCronField(fields[2], 1, 31, m.dom[:]); err != nil {
		return nil, "", err
	}
	if err := parseCronField(fields[3], 1, 12, m.months[:]); err != nil {
		return nil, "", err
	}
	if err := parseCronField(fields[4], 0, 6, m.dow[:]); err != nil {
		return nil, "", err
	}

	cur := from.Truncate(time.Minute).Add(time.Minute)
	limit := cur.Add(366 * 24 * time.Hour)
	var runs []time.Time
	for cur.Before(limit) && len(runs) < n {
		if !m.months[int(cur.Month())] {
			cur = time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, cur.Location())
			continue
		}
		if !m.dom[cur.Day()] || !m.dow[int(cur.Weekday())] {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, cur.Location())
			continue
		}
		if !m.hours[cur.Hour()] {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day(), cur.Hour()+1, 0, 0, 0, cur.Location())
			continue
		}
		if m.mins[cur.Minute()] {
			runs = append(runs, cur)
		}
		cur = cur.Add(time.Minute)
	}
	desc := fmt.Sprintf("min=%s hr=%s dom=%s mon=%s dow=%s", fields[0], fields[1], fields[2], fields[3], fields[4])
	return runs, desc, nil
}
