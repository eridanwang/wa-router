package main

import (
	"context"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

// todayCounts holds today's figures for the Sites and Site pages, "today"
// being the current day in the configured timezone.
type todayCounts struct {
	site     map[int64]int64 // counted clicks per site
	assigned map[int64]int64 // new and reassigned visitors per number
}

func (a *app) today(ctx context.Context, s *snapshot, now time.Time) (todayCounts, error) {
	from := startOfDay(now.In(s.tz))
	tc := todayCounts{site: map[int64]int64{}, assigned: map[int64]int64{}}
	rows, err := a.hourly(ctx, aggFilter{}, from, from.AddDate(0, 0, 1))
	for _, r := range rows {
		tc.site[r.siteID] += r.n
		if r.kind == kindNew || r.kind == kindReassigned {
			tc.assigned[r.numberID] += r.n
		}
	}
	return tc, err
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// ---- queries ----

// aggFilter narrows statistics to one site and/or one number; zero means all.
type aggFilter struct {
	siteID, numberID int64
}

func (f aggFilter) where(args []any) (string, []any) {
	s := ""
	if f.siteID != 0 {
		s += " AND site_id = ?"
		args = append(args, f.siteID)
	}
	if f.numberID != 0 {
		s += " AND number_id = ?"
		args = append(args, f.numberID)
	}
	return s, args
}

type hourRow struct {
	hour             int64 // Unix time / 3600
	siteID, numberID int64
	kind             int
	n                int64
}

// hourly reads the hourly aggregates for local time [from, to). Configured
// timezones have whole-hour offsets, so local days are whole UTC hours.
func (a *app) hourly(ctx context.Context, f aggFilter, from, to time.Time) ([]hourRow, error) {
	cond, args := f.where([]any{from.Unix() / 3600, to.Unix() / 3600})
	rows, err := a.store.mainR.QueryContext(ctx, `SELECT hour, site_id, number_id, kind, SUM(n) FROM agg_hourly
		WHERE hour >= ? AND hour < ?`+cond+` GROUP BY hour, site_id, number_id, kind`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hourRow
	for rows.Next() {
		var r hourRow
		if err := rows.Scan(&r.hour, &r.siteID, &r.numberID, &r.kind, &r.n); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type valueCount struct {
	value string
	n     int64
}

// topValues returns the most frequent values of one dimension.
func (a *app) topValues(ctx context.Context, dim int, f aggFilter, from, to time.Time, limit int) ([]valueCount, error) {
	cond, args := f.where([]any{dim, from.Unix() / 3600, to.Unix() / 3600})
	rows, err := a.store.mainR.QueryContext(ctx, `SELECT value, SUM(n) AS c FROM agg_dim
		WHERE dim = ? AND hour >= ? AND hour < ?`+cond+` GROUP BY value ORDER BY c DESC, value LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []valueCount
	for rows.Next() {
		var v valueCount
		if err := rows.Scan(&v.value, &v.n); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// latestClicks returns the newest 100 rows of the click log in [from, to),
// test clicks included.
func (a *app) latestClicks(ctx context.Context, f aggFilter, from, to time.Time) ([]click, error) {
	if a.store.clicksR == nil {
		return nil, a.store.clicksErr
	}
	cond, args := f.where([]any{from.Unix(), to.Unix()})
	rows, err := a.store.clicksR.QueryContext(ctx, `SELECT ts, site_id, COALESCE(number_id, 0), kind, test, country, device, app, channel, referrer
		FROM clicks WHERE ts >= ? AND ts < ?`+cond+` ORDER BY ts DESC, id DESC LIMIT 100`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []click
	for rows.Next() {
		var c click
		if err := rows.Scan(&c.ts, &c.siteID, &c.numberID, &c.kind, &c.test, &c.country, &c.device, &c.app, &c.channel, &c.referrer); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- periods ----

// period is a range of whole local days, [from, to), and the range of equal
// length before it that the tiles compare against.
type period struct {
	key              string // today, yesterday, 7d, 30d or custom
	from, to         time.Time
	prevFrom, prevTo time.Time
	days             int
	label            string // 近 7 天
	compare          string // 前 7 天
}

func resolvePeriod(key, fromDate, toDate string, now time.Time, loc *time.Location) (period, string) {
	today := startOfDay(now.In(loc))
	p := period{key: key}
	switch key {
	case "today":
		p.from, p.to, p.days, p.label = today, today.AddDate(0, 0, 1), 1, "今天"
		// Compare with yesterday up to the same hour, not the whole day.
		p.prevFrom = today.AddDate(0, 0, -1)
		p.prevTo = p.prevFrom.Add(now.Truncate(time.Hour).Add(time.Hour).Sub(today))
		p.compare = "昨天同一时段"
		return p, ""
	case "yesterday":
		p.from, p.to, p.days, p.label, p.compare = today.AddDate(0, 0, -1), today, 1, "昨天", "前一天"
	case "30d":
		p.from, p.to, p.days, p.label, p.compare = today.AddDate(0, 0, -29), today.AddDate(0, 0, 1), 30, "近 30 天", "前 30 天"
	case "custom":
		f, err1 := time.ParseInLocation("2006-01-02", fromDate, loc)
		t, err2 := time.ParseInLocation("2006-01-02", toDate, loc)
		if err1 != nil || err2 != nil {
			p, _ = resolvePeriod("7d", "", "", now, loc)
			return p, "请选择开始和结束日期。"
		}
		if t.Before(f) {
			f, t = t, f
		}
		days := int(math.Round(t.Sub(f).Hours()/24)) + 1
		if days > 366 {
			p, _ = resolvePeriod("7d", "", "", now, loc)
			return p, "自定义范围最多 366 天。"
		}
		p.from, p.to, p.days = f, t.AddDate(0, 0, 1), days
		p.label = dateText(f, now)
		if days > 1 {
			p.label += "至" + dateText(t, now)
		}
		p.compare = fmt.Sprintf("前 %d 天", days)
	default:
		p.key, p.from, p.to, p.days, p.label, p.compare = "7d", today.AddDate(0, 0, -6), today.AddDate(0, 0, 1), 7, "近 7 天", "前 7 天"
	}
	p.prevFrom, p.prevTo = p.from.AddDate(0, 0, -p.days), p.from
	return p, ""
}

func dateText(t, now time.Time) string {
	if t.Year() == now.Year() {
		return fmt.Sprintf("%d月%d日", t.Month(), t.Day())
	}
	return fmt.Sprintf("%d年%d月%d日", t.Year(), t.Month(), t.Day())
}

// ---- page data ----

type option struct {
	Value, Label string
	Selected     bool
}

type optGroup struct {
	Label   string
	Options []option
}

type statsFilters struct {
	Period   string
	From, To string // dates for the custom range fields
	Periods  []option
	Sites    []option
	Numbers  []optGroup
}

type tile struct {
	Label, Value, Change string
}

type cordGroup struct {
	Name  string
	Sub   string
	Rows  []cordRow
	Cords template.HTML
}

type cordRow struct {
	Label, Phone, Share, Status, State string
	W                                  int // share bar, as a bw* class step
}

type dayBar struct {
	Label      string
	Total      string
	Peak       bool // the busiest day shows its total
	NewH, RetH int  // bar heights, as bh* class steps
	Tip        string
}

type hourDot struct {
	Label string
	Level int // fill intensity 0-10
	Peak  bool
	Tip   string
}

type listRow struct {
	Label, Value, Pct string
	W                 int
}

type breakdown struct {
	Title string
	Rows  []listRow
}

type numberStat struct {
	Site, Label, Phone               string
	Deleted                          bool
	Assigned, Returning, Clicks, Pct string
	clicks                           int64
}

type clickRow struct {
	Time, Site, Number, Kind, Country, Device, App, Channel, Referrer string
	Test                                                              bool
}

type statsData struct {
	F          statsFilters
	Headline   string
	HasData    bool
	Groups     []cordGroup
	Tiles      []tile
	ShowDaily  bool
	DailyTitle string
	Dense      bool
	Days       []dayBar
	HourTitle  string
	Hours      []hourDot
	Lists      []breakdown
	Numbers    []numberStat
	Clicks     []clickRow
	ClicksNote string
	TZ         string
}

func (c *adminCtx) stats() {
	ctx := c.r.Context()
	q := c.r.URL.Query()
	loc := c.s.tz
	p, perr := resolvePeriod(q.Get("p"), q.Get("from"), q.Get("to"), c.now, loc)

	siteList, err := c.a.store.allSites(ctx)
	if err != nil {
		c.fail(err)
		return
	}
	numberList, err := c.a.store.allNumbers(ctx)
	if err != nil {
		c.fail(err)
		return
	}
	sites := map[int64]siteInfo{}
	for _, s := range siteList {
		sites[s.id] = s
	}
	numbers := map[int64]numberInfo{}
	for _, n := range numberList {
		numbers[n.id] = n
	}
	f := aggFilter{siteID: parseID(q.Get("site")), numberID: parseID(q.Get("number"))}
	if _, ok := sites[f.siteID]; !ok {
		f.siteID = 0
	}
	if n, ok := numbers[f.numberID]; !ok || (f.siteID != 0 && n.siteID != f.siteID) {
		f.numberID = 0
	}

	rows, err := c.a.hourly(ctx, f, p.from, p.to)
	if err != nil {
		c.fail(err)
		return
	}
	prevRows, err := c.a.hourly(ctx, f, p.prevFrom, p.prevTo)
	if err != nil {
		c.fail(err)
		return
	}
	var kinds, prevKinds [kindUnavailable + 1]int64 // indexed by kind
	assigned := map[int64]int64{}
	for _, r := range rows {
		if r.kind >= kindNew && r.kind <= kindUnavailable {
			kinds[r.kind] += r.n
		}
		if r.kind == kindNew || r.kind == kindReassigned {
			assigned[r.numberID] += r.n
		}
	}
	for _, r := range prevRows {
		if r.kind >= kindNew && r.kind <= kindUnavailable {
			prevKinds[r.kind] += r.n
		}
	}
	total := kinds[kindNew] + kinds[kindReturning] + kinds[kindReassigned] + kinds[kindUnavailable]

	d := statsData{
		F:       c.statsFilters(p, f, siteList, numberList),
		HasData: total > 0,
		Groups:  c.cordGroups(f, assigned),
		TZ:      c.s.tzName + "（" + utcOffset(zoneOffset(c.now, loc)) + "）",
	}
	d.Headline = p.label + "分流了 " + formatCount(total) + " 次点击"
	if total == 0 {
		d.Headline = p.label + "还没有点击"
	}
	for _, k := range []int{kindNew, kindReturning, kindReassigned, kindUnavailable} {
		d.Tiles = append(d.Tiles, tile{Label: kindLabels[k], Value: formatCount(kinds[k]), Change: changeText(kinds[k], prevKinds[k], p.compare)})
	}
	if total > 0 {
		d.ShowDaily = p.days > 1
		d.DailyTitle, d.Days = dailyBars(rows, p, c.now, loc)
		d.Dense = p.days > 14
		d.HourTitle, d.Hours = hourDots(rows, loc)
		for _, dim := range []int{dimCountry, dimApp, dimChannel, dimDevice, dimReferrer} {
			vals, err := c.a.topValues(ctx, dim, f, p.from, p.to, 6)
			if err != nil {
				c.fail(err)
				return
			}
			d.Lists = append(d.Lists, makeBreakdown(dim, vals, total))
		}
		d.Numbers = numberTable(rows, sites, numbers)
	}
	clicks, err := c.a.latestClicks(ctx, f, p.from, p.to)
	switch {
	case err != nil:
		d.ClicksNote = "点击明细暂时无法读取：" + err.Error()
	case len(clicks) == 0:
		d.ClicksNote = "这段时间没有点击记录。"
	}
	for _, cl := range clicks {
		d.Clicks = append(d.Clicks, clickRowOf(cl, sites, numbers, loc))
	}
	c.render(http.StatusOK, "stats", &view{Title: "统计", Nav: "stats", Data: d, Error: perr})
}

func zoneOffset(t time.Time, loc *time.Location) int {
	_, off := t.In(loc).Zone()
	return off
}

func (c *adminCtx) statsFilters(p period, f aggFilter, siteList []siteInfo, numberList []numberInfo) statsFilters {
	sf := statsFilters{Period: p.key, From: p.from.Format("2006-01-02"), To: p.to.AddDate(0, 0, -1).Format("2006-01-02")}
	for _, o := range [][2]string{{"today", "今天"}, {"yesterday", "昨天"}, {"7d", "近 7 天"}, {"30d", "近 30 天"}, {"custom", "自定义"}} {
		sf.Periods = append(sf.Periods, option{Value: o[0], Label: o[1], Selected: o[0] == p.key})
	}
	sf.Sites = []option{{Value: "", Label: "全部网站"}}
	names := map[int64]string{}
	for _, s := range siteList {
		names[s.id] = s.name
		if s.deleted && s.id != f.siteID {
			continue
		}
		label := s.name
		if s.deleted {
			label += "（已删除）"
		}
		sf.Sites = append(sf.Sites, option{Value: fmt.Sprint(s.id), Label: label, Selected: s.id == f.siteID})
	}
	groups := map[int64]*optGroup{}
	var order []int64
	for _, n := range numberList {
		if (f.siteID != 0 && n.siteID != f.siteID) || (n.deleted && n.id != f.numberID) {
			continue
		}
		g := groups[n.siteID]
		if g == nil {
			g = &optGroup{Label: names[n.siteID]}
			groups[n.siteID] = g
			order = append(order, n.siteID)
		}
		label := n.label
		if n.deleted {
			label += "（已删除）"
		}
		g.Options = append(g.Options, option{Value: fmt.Sprint(n.id), Label: label, Selected: n.id == f.numberID})
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	for _, id := range order {
		sf.Numbers = append(sf.Numbers, *groups[id])
	}
	return sf
}

// cordGroups builds the diagram at the top of Statistics: each site in view
// with cords to its numbers, thicker for numbers that were assigned more
// new visitors in the period.
func (c *adminCtx) cordGroups(f aggFilter, assigned map[int64]int64) []cordGroup {
	var total, top int64
	for _, n := range assigned {
		total += n
		top = max(top, n)
	}
	var out []cordGroup
	for _, st := range c.s.sites {
		if f.siteID != 0 && st.id != f.siteID {
			continue
		}
		v := c.describeSite(st, todayCounts{})
		var rows []cordRow
		var cords []cord
		var shown []numberView
		for _, nv := range v.Numbers {
			if f.numberID != 0 && nv.ID != f.numberID {
				continue
			}
			a := assigned[nv.ID]
			rows = append(rows, cordRow{Label: nv.Label, Phone: nv.Phone, Share: shareText(a, total),
				W: percentClass(a, top, 100), Status: nv.Status, State: nv.State})
			cords = append(cords, cord{state: nv.State, width: 3 + 7*float64(a)/float64(max(top, 1))})
			shown = append(shown, nv)
		}
		if len(rows) == 0 {
			continue
		}
		out = append(out, cordGroup{
			Name:  st.name,
			Sub:   fmt.Sprintf("/%s，%d 个号码", st.slug, len(st.numbers)),
			Rows:  rows,
			Cords: cordsSVG(cords, statsRowHeight, true, cordLabel(st.name, shown)),
		})
	}
	return out
}

// changeText compares a tile with the period before: 比前 7 天 +15%.
func changeText(cur, prev int64, compare string) string {
	if prev == 0 {
		if cur == 0 {
			return ""
		}
		return compare + "没有数据"
	}
	pct := int(math.Round(float64(cur-prev) / float64(prev) * 100))
	switch {
	case pct > 0:
		return fmt.Sprintf("比%s +%d%%", compare, pct)
	case pct < 0:
		return fmt.Sprintf("比%s −%d%%", compare, -pct)
	}
	return "和" + compare + "持平"
}

var weekdays = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// dailyBars stacks each day's new visitors (new and reassigned) under its
// returning visitors.
func dailyBars(rows []hourRow, p period, now time.Time, loc *time.Location) (string, []dayBar) {
	n := p.days
	newc, ret := make([]int64, n), make([]int64, n)
	index := map[string]int{}
	days := make([]time.Time, n)
	for i := range days {
		days[i] = p.from.AddDate(0, 0, i)
		index[days[i].Format("2006-01-02")] = i
	}
	for _, r := range rows {
		i, ok := index[time.Unix(r.hour*3600, 0).In(loc).Format("2006-01-02")]
		if !ok {
			continue
		}
		switch r.kind {
		case kindNew, kindReassigned:
			newc[i] += r.n
		case kindReturning:
			ret[i] += r.n
		}
	}
	var top int64
	peak, best := -1, -1
	for i := range days {
		if t := newc[i] + ret[i]; t > top {
			top, peak = t, i
		}
		if best < 0 || newc[i] > newc[best] {
			best = i
		}
	}
	todayKey := now.In(loc).Format("2006-01-02")
	bars := make([]dayBar, n)
	for i, d := range days {
		isToday := d.Format("2006-01-02") == todayKey
		bars[i] = dayBar{
			Total: formatCount(newc[i] + ret[i]),
			Peak:  i == peak,
			NewH:  percentClass(newc[i], top, 86),
			RetH:  percentClass(ret[i], top, 86),
			Tip: fmt.Sprintf("%d月%d日 %s：新访客 %s，回访 %s", d.Month(), d.Day(), weekdays[d.Weekday()],
				formatCount(newc[i]), formatCount(ret[i])),
		}
		short := fmt.Sprintf("%d/%d", d.Month(), d.Day())
		if isToday {
			short = "今天"
		}
		switch {
		case n <= 7:
			bars[i].Label = short
		case n <= 31:
			if i%5 == 0 || i == n-1 {
				bars[i].Label = short
			}
		default:
			if i == 0 || d.Day() == 1 {
				bars[i].Label = fmt.Sprintf("%d月", d.Month())
			}
		}
	}
	title := "每天的新访客"
	if best >= 0 && newc[best] > 0 {
		d := days[best]
		switch {
		case d.Format("2006-01-02") == todayKey:
			title = "今天的新访客最多"
		case n <= 7:
			title = weekdays[d.Weekday()] + "的新访客最多"
		default:
			title = fmt.Sprintf("%d月%d日的新访客最多", d.Month(), d.Day())
		}
	}
	return title, bars
}

// hourDots shades each hour of the day by its share of the busiest hour.
func hourDots(rows []hourRow, loc *time.Location) (string, []hourDot) {
	var counts [24]int64
	for _, r := range rows {
		counts[time.Unix(r.hour*3600, 0).In(loc).Hour()] += r.n
	}
	peak := 0
	for h := range counts {
		if counts[h] > counts[peak] {
			peak = h
		}
	}
	dots := make([]hourDot, 24)
	for h := range dots {
		level := 0
		if counts[peak] > 0 {
			level = int(math.Round(float64(counts[h]) / float64(counts[peak]) * 10))
		}
		dots[h] = hourDot{Label: fmt.Sprintf("%02d", h), Level: level, Peak: counts[peak] > 0 && h == peak,
			Tip: fmt.Sprintf("%02d:00–%02d:00：%s 次点击", h, (h+1)%24, formatCount(counts[h]))}
	}
	if counts[peak] == 0 {
		return "按小时分布", dots
	}
	return fmt.Sprintf("%s %d 点最忙", dayPart(peak), peak), dots
}

func dayPart(hour int) string {
	switch {
	case hour < 6:
		return "凌晨"
	case hour < 9:
		return "早上"
	case hour < 12:
		return "上午"
	case hour < 13:
		return "中午"
	case hour < 18:
		return "下午"
	}
	return "晚上"
}

// makeBreakdown lists the top five values of a dimension and folds the rest,
// including channel tags and referrers beyond the daily cap, into 其他.
func makeBreakdown(dim int, vals []valueCount, total int64) breakdown {
	var shown []valueCount
	for _, v := range vals {
		if v.value != otherValue && len(shown) < 5 {
			shown = append(shown, v)
		}
	}
	rest := total
	top := int64(0)
	for _, v := range shown {
		rest -= v.n
		top = max(top, v.n)
	}
	top = max(top, rest)
	b := breakdown{Title: dimTitle(dim, shown, total)}
	for _, v := range shown {
		b.Rows = append(b.Rows, listRow{Label: dimLabel(dim, v.value), Value: formatCount(v.n), Pct: pctText(v.n, total), W: percentClass(v.n, top, 100)})
	}
	if rest > 0 {
		b.Rows = append(b.Rows, listRow{Label: "其他", Value: formatCount(rest), Pct: pctText(rest, total), W: percentClass(rest, top, 100)})
	}
	return b
}

// dimTitle states the leading value as the list's heading.
func dimTitle(dim int, shown []valueCount, total int64) string {
	if len(shown) == 0 || total == 0 {
		return map[int]string{dimCountry: "国家", dimApp: "打开方式", dimChannel: "渠道标记", dimDevice: "设备", dimReferrer: "来源网站"}[dim]
	}
	v, pct := shown[0], pctText(shown[0].n, total)
	switch dim {
	case dimCountry:
		if v.value == "" {
			return pct + " 的点击无法识别国家"
		}
		return pct + " 的点击来自" + countryName(v.value)
	case dimApp:
		switch v.value {
		case "browser":
			return pct + " 在浏览器中打开"
		case "other_app":
			return pct + " 在其他 App 中打开"
		}
		return pct + " 在 " + dimLabel(dim, v.value) + " 内置浏览器中打开"
	case dimChannel:
		if v.value == "" {
			return pct + " 的点击没有渠道标记"
		}
		return v.value + " 带来 " + pct + " 的点击"
	case dimDevice:
		return pct + " 来自" + map[string]string{"android": "安卓手机", "ios": "iPhone 和 iPad", "desktop": "电脑", "other": "其他设备"}[v.value]
	default:
		if v.value == "" {
			return pct + " 是直接访问"
		}
		return pct + " 来自 " + v.value
	}
}

func dimLabel(dim int, v string) string {
	switch dim {
	case dimCountry:
		return countryName(v)
	case dimApp:
		return appLabels[v]
	case dimDevice:
		return deviceLabels[v]
	case dimChannel:
		if v == "" {
			return "无标记"
		}
	case dimReferrer:
		if v == "" {
			return "直接访问"
		}
	}
	return v
}

var appLabels = map[string]string{
	"browser": "浏览器", "facebook": "Facebook", "instagram": "Instagram", "messenger": "Messenger",
	"tiktok": "TikTok", "snapchat": "Snapchat", "other_app": "其他 App",
}

var deviceLabels = map[string]string{"android": "安卓", "ios": "iPhone / iPad", "desktop": "电脑", "other": "其他"}

var kindLabels = [...]string{kindNew: "新访客", kindReturning: "回访", kindReassigned: "转分配", kindUnavailable: "无可用号码"}

func pctText(part, total int64) string {
	if total <= 0 {
		return "0%"
	}
	p := float64(part) / float64(total) * 100
	if p > 0 && p < 1 {
		return "<1%"
	}
	return fmt.Sprintf("%.0f%%", p)
}

func shareText(part, total int64) string {
	if total <= 0 {
		return "0%"
	}
	return fmt.Sprintf("%.1f%%", float64(part)/float64(total)*100)
}

// numberTable sums the period per number, deleted numbers included.
func numberTable(rows []hourRow, sites map[int64]siteInfo, numbers map[int64]numberInfo) []numberStat {
	type sums struct{ assigned, returning int64 }
	per := map[int64]*sums{}
	var all int64
	for _, r := range rows {
		if r.numberID == 0 {
			continue
		}
		s := per[r.numberID]
		if s == nil {
			s = &sums{}
			per[r.numberID] = s
		}
		switch r.kind {
		case kindNew, kindReassigned:
			s.assigned += r.n
		case kindReturning:
			s.returning += r.n
		}
		all += r.n
	}
	var out []numberStat
	for id, s := range per {
		ni := numbers[id]
		clicks := s.assigned + s.returning
		out = append(out, numberStat{
			Site: sites[ni.siteID].name, Label: ni.label, Phone: "+" + ni.phone, Deleted: ni.deleted,
			Assigned: formatCount(s.assigned), Returning: formatCount(s.returning), Clicks: formatCount(clicks),
			Pct: shareText(clicks, all), clicks: clicks,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].clicks != out[j].clicks {
			return out[i].clicks > out[j].clicks
		}
		return out[i].Label < out[j].Label
	})
	return out
}

func clickRowOf(c click, sites map[int64]siteInfo, numbers map[int64]numberInfo, loc *time.Location) clickRow {
	row := clickRow{
		Time:     time.Unix(c.ts, 0).In(loc).Format("01-02 15:04:05"),
		Site:     sites[c.siteID].name,
		Number:   "—",
		Test:     c.test,
		Country:  countryName(c.country),
		Channel:  c.channel,
		Referrer: c.referrer,
	}
	if n, ok := numbers[c.numberID]; ok {
		row.Number = n.label
	}
	if c.kind >= 1 && c.kind < len(kindLabels) {
		row.Kind = kindLabels[c.kind]
	}
	if c.device >= 1 && c.device < len(deviceNames) {
		row.Device = deviceLabels[deviceNames[c.device]]
	}
	if c.app >= 1 && c.app < len(appNames) {
		row.App = appLabels[appNames[c.app]]
	}
	if row.Channel == "" {
		row.Channel = "—"
	}
	if row.Referrer == "" {
		row.Referrer = "直接访问"
	}
	return row
}

// countryName gives the Chinese name of an ISO country code from Cloudflare.
func countryName(code string) string {
	switch code {
	case "":
		return "未知"
	case "T1":
		return "Tor 网络"
	}
	if name, ok := countryNames[code]; ok {
		return name
	}
	return code
}

var countryNames = func() map[string]string {
	m := map[string]string{}
	for _, entry := range strings.Fields(countryTable) {
		m[entry[:2]] = entry[2:]
	}
	return m
}()

// countryTable lists ISO 3166-1 alpha-2 codes, each followed by its Chinese
// name; XK is Kosovo as Cloudflare reports it.
const countryTable = `
AD安道尔 AE阿联酋 AF阿富汗 AG安提瓜和巴布达 AI安圭拉 AL阿尔巴尼亚 AM亚美尼亚 AO安哥拉 AQ南极洲 AR阿根廷
AS美属萨摩亚 AT奥地利 AU澳大利亚 AW阿鲁巴 AX奥兰群岛 AZ阿塞拜疆 BA波黑 BB巴巴多斯 BD孟加拉国 BE比利时
BF布基纳法索 BG保加利亚 BH巴林 BI布隆迪 BJ贝宁 BL圣巴泰勒米 BM百慕大 BN文莱 BO玻利维亚 BQ荷兰加勒比区
BR巴西 BS巴哈马 BT不丹 BV布韦岛 BW博茨瓦纳 BY白俄罗斯 BZ伯利兹 CA加拿大 CC科科斯群岛 CD刚果（金）
CF中非 CG刚果（布） CH瑞士 CI科特迪瓦 CK库克群岛 CL智利 CM喀麦隆 CN中国 CO哥伦比亚 CR哥斯达黎加
CU古巴 CV佛得角 CW库拉索 CX圣诞岛 CY塞浦路斯 CZ捷克 DE德国 DJ吉布提 DK丹麦 DM多米尼克
DO多米尼加 DZ阿尔及利亚 EC厄瓜多尔 EE爱沙尼亚 EG埃及 EH西撒哈拉 ER厄立特里亚 ES西班牙 ET埃塞俄比亚 FI芬兰
FJ斐济 FK福克兰群岛 FM密克罗尼西亚 FO法罗群岛 FR法国 GA加蓬 GB英国 GD格林纳达 GE格鲁吉亚 GF法属圭亚那
GG根西 GH加纳 GI直布罗陀 GL格陵兰 GM冈比亚 GN几内亚 GP瓜德罗普 GQ赤道几内亚 GR希腊 GS南乔治亚和南桑威奇群岛
GT危地马拉 GU关岛 GW几内亚比绍 GY圭亚那 HK中国香港 HM赫德岛和麦克唐纳群岛 HN洪都拉斯 HR克罗地亚 HT海地 HU匈牙利
ID印度尼西亚 IE爱尔兰 IL以色列 IM马恩岛 IN印度 IO英属印度洋领地 IQ伊拉克 IR伊朗 IS冰岛 IT意大利
JE泽西 JM牙买加 JO约旦 JP日本 KE肯尼亚 KG吉尔吉斯斯坦 KH柬埔寨 KI基里巴斯 KM科摩罗 KN圣基茨和尼维斯
KP朝鲜 KR韩国 KW科威特 KY开曼群岛 KZ哈萨克斯坦 LA老挝 LB黎巴嫩 LC圣卢西亚 LI列支敦士登 LK斯里兰卡
LR利比里亚 LS莱索托 LT立陶宛 LU卢森堡 LV拉脱维亚 LY利比亚 MA摩洛哥 MC摩纳哥 MD摩尔多瓦 ME黑山
MF法属圣马丁 MG马达加斯加 MH马绍尔群岛 MK北马其顿 ML马里 MM缅甸 MN蒙古 MO中国澳门 MP北马里亚纳群岛 MQ马提尼克
MR毛里塔尼亚 MS蒙特塞拉特 MT马耳他 MU毛里求斯 MV马尔代夫 MW马拉维 MX墨西哥 MY马来西亚 MZ莫桑比克 NA纳米比亚
NC新喀里多尼亚 NE尼日尔 NF诺福克岛 NG尼日利亚 NI尼加拉瓜 NL荷兰 NO挪威 NP尼泊尔 NR瑙鲁 NU纽埃
NZ新西兰 OM阿曼 PA巴拿马 PE秘鲁 PF法属波利尼西亚 PG巴布亚新几内亚 PH菲律宾 PK巴基斯坦 PL波兰 PM圣皮埃尔和密克隆
PN皮特凯恩群岛 PR波多黎各 PS巴勒斯坦 PT葡萄牙 PW帕劳 PY巴拉圭 QA卡塔尔 RE留尼汪 RO罗马尼亚 RS塞尔维亚
RU俄罗斯 RW卢旺达 SA沙特阿拉伯 SB所罗门群岛 SC塞舌尔 SD苏丹 SE瑞典 SG新加坡 SH圣赫勒拿 SI斯洛文尼亚
SJ斯瓦尔巴和扬马延 SK斯洛伐克 SL塞拉利昂 SM圣马力诺 SN塞内加尔 SO索马里 SR苏里南 SS南苏丹 ST圣多美和普林西比 SV萨尔瓦多
SX荷属圣马丁 SY叙利亚 SZ埃斯瓦蒂尼 TC特克斯和凯科斯群岛 TD乍得 TF法属南部领地 TG多哥 TH泰国 TJ塔吉克斯坦 TK托克劳
TL东帝汶 TM土库曼斯坦 TN突尼斯 TO汤加 TR土耳其 TT特立尼达和多巴哥 TV图瓦卢 TW中国台湾 TZ坦桑尼亚 UA乌克兰
UG乌干达 UM美国本土外小岛屿 US美国 UY乌拉圭 UZ乌兹别克斯坦 VA梵蒂冈 VC圣文森特和格林纳丁斯 VE委内瑞拉 VG英属维尔京群岛 VI美属维尔京群岛
VN越南 VU瓦努阿图 WF瓦利斯和富图纳 WS萨摩亚 XK科索沃 YE也门 YT马约特 ZA南非 ZM赞比亚 ZW津巴布韦
`
