package usage

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	TrendsPath = "/usage/trends"

	// maxPoints 是一条折线大约画多少个点，更密的采样合并成每段的最高值。
	maxPoints = 180
	// minCoverage 是推算日均消耗至少需要的时长。“24 小时”范围内首末两次采样总会略少于
	// 24 小时，所以留一些余量。
	minCoverage = 20 * time.Hour
)

const trendsTemplate = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>用量趋势</title>
  <style>
` + baseStyle + `    main { width: min(1120px, calc(100% - 32px)); }
    .muted { color: var(--muted); font-size: 14px; }
    .warn { color: var(--warn); font-weight: 600; }
    .filters { display: flex; flex-wrap: wrap; gap: 10px 28px; margin: 18px 0; font-size: 14px; }
    .filters div { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
    .filters a { padding: 3px 11px; border: 1px solid var(--border); border-radius: 8px; color: var(--accent); text-decoration: none; }
    .filters a:hover { background: var(--quote); }
    .filters a[aria-current] { border-color: var(--accent); background: var(--quote); font-weight: 600; }
    table { width: 100%; border-collapse: collapse; font-variant-numeric: tabular-nums; }
    th, td { padding: 12px 10px; border-bottom: 1px solid var(--border); text-align: left; }
    th { color: var(--muted); font-size: 14px; font-weight: 500; white-space: nowrap; }
    td { line-height: 1.45; white-space: nowrap; }
    td:first-child { width: 17%; font-weight: 600; white-space: normal; overflow-wrap: anywhere; }
    td:first-child .muted { font-weight: 400; }
    .chart { width: 42%; }
    th.chart div { display: flex; justify-content: space-between; padding-left: 38px; }
    .plot { position: relative; height: 72px; margin-left: 38px; touch-action: pan-y; }
    .plot svg { display: block; width: 100%; height: 100%; overflow: visible; }
    .plot path { fill: none; vector-effect: non-scaling-stroke; }
    .grid { stroke: var(--border); stroke-width: 1; }
    .limit { stroke: var(--muted); stroke-width: 1.5; stroke-dasharray: 6 4; }
    .line { stroke: var(--series); stroke-width: 2; stroke-linecap: round; stroke-linejoin: round; }
    .ring { stroke: var(--surface); stroke-width: 12; stroke-linecap: round; }
    .dot { stroke: var(--series); stroke-width: 8; stroke-linecap: round; }
    .hair { stroke: var(--muted); stroke-width: 1; }
    .tick { position: absolute; right: 100%; margin-right: 8px; color: var(--muted); font-size: 11px; line-height: 1; transform: translateY(-50%); }
    .tip {
      position: absolute;
      z-index: 1;
      bottom: 100%;
      padding: 3px 9px;
      border: 1px solid var(--border);
      border-radius: 6px;
      background: var(--surface);
      box-shadow: var(--shadow);
      color: var(--muted);
      font-size: 13px;
      white-space: nowrap;
      pointer-events: none;
    }
    .tip b { color: var(--text); }
    .plot:focus-visible, a:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
    @media (max-width: 760px) {
      main { width: 100%; margin: 0; padding: 20px; border: 0; border-radius: 0; box-shadow: none; }
      thead { display: none; }
      table, tbody, tr, td { display: block; }
      tr { padding: 14px 0; border-bottom: 1px solid var(--border); }
      td { display: flex; justify-content: space-between; gap: 16px; padding: 3px 0; border: 0; text-align: right; }
      td::before { content: attr(data-label); color: var(--muted); }
      td:first-child { width: auto; text-align: left; }
      td.chart { display: block; width: auto; padding: 12px 0; }
      td:first-child::before, td.chart::before { content: none; }
    }
  </style>
</head>
<body>
  <main>
    <nav aria-label="页面操作">
      <a href="/usage">用量汇总</a>
      <a href="/accounts">到期与开票</a>
    </nav>
    <h1>用量趋势</h1>
    <div class="filters">
      <div role="group" aria-label="时间范围">{{range .Ranges}}<a href="/usage/trends?range={{.Value}}&amp;level={{$.Level}}"{{if eq .Value $.Range}} aria-current="true"{{end}}>{{.Label}}</a>{{end}}</div>
      <div role="group" aria-label="额度周期">{{range .Levels}}<a href="/usage/trends?range={{$.Range}}&amp;level={{.}}"{{if eq . $.Level}} aria-current="true"{{end}}>{{level .}}额度</a>{{end}}</div>
    </div>
    {{- if .Rows}}
    {{- if .RunningOut}}
    <p><span class="warn">{{.RunningOut}} 个账号</span>按这段时间的平均速度会在重置前用完，排在最前。</p>
    {{- end}}
    <p class="muted">{{.Start}} 至 {{.End}}，虚线是 {{.Threshold}}% 预警线。日均消耗是平均每天用掉一个周期总额度的百分之几，跨重置累计；记录不足一天时不推算。</p>
    <table>
      <thead><tr><th>账号</th><th class="chart"><div><span>{{.Start}}</span><span>{{.End}}</span></div></th><th>最新</th><th>最高</th><th>日均消耗</th>{{if .Forecasts}}<th>重置前预计</th>{{end}}</tr></thead>
      <tbody>
      {{- range .Rows}}
        <tr>
          <td><span>{{.Account}}<br><span class="muted">{{.Provider}}</span></span></td>
          <td class="chart">
            <div class="plot" tabindex="0" role="img" aria-label="{{.Account}} 用量走势，最新 {{.Latest}}，最高 {{.Peak}}" data-start="{{$.WallStart}}" data-minutes="{{$.Minutes}}">
              <span class="tick" style="top: 0">100%</span><span class="tick" style="top: 100%">0</span>
              <svg viewBox="0 0 {{$.Minutes}} 100" preserveAspectRatio="none" aria-hidden="true">
                <path class="grid" d="M0 0H{{$.Minutes}}M0 50H{{$.Minutes}}M0 100H{{$.Minutes}}"/>
                <path class="limit" d="M0 {{$.LimitY}}H{{$.Minutes}}"/>
                <path class="line" d="{{.Line}}"/>
                <path class="hair"/>
                <path class="ring" d="{{.Dot}}"/>
                <path class="dot" d="{{.Dot}}"/>
              </svg>
            </div>
          </td>
          <td data-label="最新"><span>{{.Latest}}<br><span class="muted">{{.LatestAt}}</span></span></td>
          <td data-label="最高">{{.Peak}}</td>
          <td data-label="日均消耗">{{.Daily}}</td>
          {{- if $.Forecasts}}
          <td data-label="重置前预计">{{if .RunsOut}}<span class="warn">{{.Forecast}}</span>{{else}}{{.Forecast}}{{end}}</td>
          {{- end}}
        </tr>
      {{- end}}
      </tbody>
    </table>
    {{- else}}
    <blockquote><p>这段时间没有{{level .Level}}额度的记录。每次定时轮询会记录一次，可以换一个周期或稍后再看。</p></blockquote>
    {{- end}}
  </main>
  <script>` + trendsScript + `</script>
</body>
</html>
`

// trendsScript shows the reading under the pointer. 折线的横坐标是从起点开始的分钟数，
// data-start 是按配置时区换算的起点，所以这里统一按 UTC 格式化。
const trendsScript = `
for (const plot of document.querySelectorAll(".plot")) {
  const points = [...plot.querySelector(".line").getAttribute("d").matchAll(/[ML](\d+) (-?[\d.]+)/g)].map((match) => [Number(match[1]), Number(match[2])]);
  const minutes = Number(plot.dataset.minutes), marks = plot.querySelectorAll(".ring, .dot"), hair = plot.querySelector(".hair");
  const latest = marks[0].getAttribute("d"), tip = document.createElement("div"), value = document.createElement("b");
  let index = points.length - 1;
  const show = (next) => {
    index = Math.max(0, Math.min(points.length - 1, next));
    const [x, y] = points[index], time = new Date((Number(plot.dataset.start) + x * 60) * 1000).toISOString();
    hair.setAttribute("d", "M" + x + " 0V100");
    marks.forEach((mark) => mark.setAttribute("d", "M" + x + " " + y + "h0"));
    value.textContent = (100 - y).toFixed(1) + "%";
    tip.replaceChildren(value, " " + time.slice(5, 16).replace("T", " "));
    tip.style.left = x / minutes * 100 + "%";
    tip.style.transform = "translateX(" + -x / minutes * 100 + "%)";
    plot.append(tip);
  };
  const hide = () => {
    tip.remove();
    hair.removeAttribute("d");
    marks.forEach((mark) => mark.setAttribute("d", latest));
    index = points.length - 1;
  };
  const follow = (event) => {
    const box = plot.getBoundingClientRect(), x = (event.clientX - box.left) / box.width * minutes;
    show(points.reduce((best, point, i) => Math.abs(point[0] - x) < Math.abs(points[best][0] - x) ? i : best, 0));
  };
  tip.className = "tip";
  plot.addEventListener("pointerdown", follow);
  plot.addEventListener("pointermove", follow);
  plot.addEventListener("pointerleave", hide);
  plot.addEventListener("focus", () => show(index));
  plot.addEventListener("blur", hide);
  plot.addEventListener("keydown", (event) => {
    const step = { ArrowLeft: -1, ArrowRight: 1 }[event.key];
    if (step) { event.preventDefault(); show(index + step); }
  });
}
`

var trendsContentSecurityPolicy = func() string {
	sum := sha256.Sum256([]byte(trendsScript))
	return contentSecurityPolicy + "; script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

var parsedTrendsTemplate = template.Must(template.New("trends").Funcs(template.FuncMap{"level": model.LevelLabel}).Parse(trendsTemplate))

type trendRange struct {
	Value, Label string
	duration     time.Duration
}

var trendRanges = []trendRange{
	{"24h", "24 小时", 24 * time.Hour},
	{"7d", "7 天", 7 * 24 * time.Hour},
	{"30d", "30 天", 30 * 24 * time.Hour},
	{"90d", "90 天", 90 * 24 * time.Hour},
}

// History returns the recorded samples of one quota window.
type History func(ctx context.Context, level string, since time.Time) ([]model.UsageSeries, error)

type TrendsOptions struct {
	History History
	// PollInterval 是采样间隔，连续缺少几次采样时折线断开。
	PollInterval time.Duration
	Threshold    float64
	Location     *time.Location
	Logger       *slog.Logger
	Now          func() time.Time
}

type TrendsHandler struct{ options TrendsOptions }

type trendsPage struct {
	Ranges       []trendRange
	Levels       []string
	Range, Level string
	Start, End   string
	WallStart    int64
	Minutes      int
	Threshold    float64
	LimitY       float64
	Forecasts    bool
	RunningOut   int
	Rows         []trendRow
}

type trendRow struct {
	Account, Provider, Line, Dot  string
	Latest, LatestAt, Peak, Daily string
	Forecast                      string
	RunsOut                       bool
}

func NewTrendsHandler(options TrendsOptions) (*TrendsHandler, error) {
	if options.History == nil {
		return nil, errors.New("历史用量查询函数不能为空")
	}
	if options.Location == nil {
		options.Location = time.Local
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &TrendsHandler{options: options}, nil
}

func (handler *TrendsHandler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	setSecurityHeaders(writer.Header())
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	level := cmp.Or(request.URL.Query().Get("level"), model.LevelWeekly)
	value := cmp.Or(request.URL.Query().Get("range"), "7d")
	selected := slices.IndexFunc(trendRanges, func(candidate trendRange) bool { return candidate.Value == value })
	if selected < 0 || !slices.Contains(model.CanonicalLevels, level) {
		http.Error(writer, "unsupported range or level", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), queryTimeout)
	defer cancel()
	now := handler.options.Now()
	history, err := handler.options.History(ctx, level, now.Add(-trendRanges[selected].duration))
	if err != nil {
		handler.options.Logger.Error("读取用量趋势失败", "error", err)
		http.Error(writer, "failed to read usage history", http.StatusInternalServerError)
		return
	}
	page := handler.buildPage(history, level, now)
	page.Range = value

	var body bytes.Buffer
	if err := parsedTrendsTemplate.Execute(&body, page); err != nil {
		handler.options.Logger.Error("渲染用量趋势页面失败", "error", err)
		http.Error(writer, "failed to render usage trends", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Security-Policy", trendsContentSecurityPolicy)
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = writer.Write(body.Bytes())
}

func (handler *TrendsHandler) buildPage(history []model.UsageSeries, level string, now time.Time) trendsPage {
	// 5 小时额度用得很集中，按全天平均推算没有意义。
	forecasts := level != model.LevelSession
	page := trendsPage{Ranges: trendRanges, Levels: model.CanonicalLevels, Level: level, Forecasts: forecasts, Threshold: handler.options.Threshold, LimitY: 100 - handler.options.Threshold}
	if len(history) == 0 {
		return page
	}
	// 记录还不满所选范围时从第一条记录画起，否则刚开始使用时图上几乎全是空白。
	start := now.Add(-time.Hour)
	for _, series := range history {
		if first := series.Samples[0].At; first.Before(start) {
			start = first
		}
	}
	step := now.Sub(start) / maxPoints
	gap := 3 * max(step, handler.options.PollInterval)

	format := func(at time.Time) string { return at.In(handler.options.Location).Format("01-02 15:04") }
	_, offset := start.In(handler.options.Location).Zone()
	page.Start, page.End = format(start), format(now)
	page.WallStart, page.Minutes = start.Unix()+int64(offset), int(now.Sub(start).Minutes())

	trends := make([]trend, len(history))
	for index, series := range history {
		trends[index] = analyze(series, now, forecasts)
	}
	// 最早用完的排在最前，其余按最新用量从高到低。
	slices.SortStableFunc(trends, func(left, right trend) int {
		if left.runsOut() != right.runsOut() {
			if left.runsOut() {
				return -1
			}
			return 1
		}
		return cmp.Or(left.exhaustedAt.Compare(right.exhaustedAt), cmp.Compare(right.latest.Percent, left.latest.Percent))
	})
	for _, trend := range trends {
		row := trendRow{
			Account:  trend.Account,
			Provider: model.ProviderLabel(trend.Provider),
			Line:     linePath(trend.Samples, start, step, gap),
			Dot:      fmt.Sprintf("M%d %.1fh0", int(trend.latest.At.Sub(start).Minutes()), 100-trend.latest.Percent),
			Latest:   model.FormatPercent(trend.latest.Percent),
			LatestAt: format(trend.latest.At),
			Peak:     model.FormatPercent(trend.peak),
			Daily:    "—",
			Forecast: "—",
			RunsOut:  trend.runsOut(),
		}
		if trend.daily >= 0 {
			row.Daily = model.FormatPercent(trend.daily)
		}
		switch {
		case row.RunsOut && trend.latest.Percent >= 100:
			row.Forecast = "已用完"
		case row.RunsOut:
			row.Forecast = trend.exhaustedAt.In(handler.options.Location).Format("约 01-02 15 时用完")
		case trend.atReset >= 0:
			row.Forecast = fmt.Sprintf("约用到 %.0f%%", trend.atReset)
		}
		if row.RunsOut {
			page.RunningOut++
		}
		page.Rows = append(page.Rows, row)
	}
	return page
}

// trend is what the samples of one account say. daily and atReset are negative
// when they cannot be computed.
type trend struct {
	model.UsageSeries
	latest model.UsageSample
	peak   float64
	// daily 是平均每天消耗的百分比，atReset 是照此速度到重置时的用量。
	daily, atReset float64
	// exhaustedAt 是重置前用完额度的时间，不会用完时为零。
	exhaustedAt time.Time
}

func (trend trend) runsOut() bool { return !trend.exhaustedAt.IsZero() }

func analyze(series model.UsageSeries, now time.Time, forecast bool) trend {
	samples := series.Samples
	result := trend{UsageSeries: series, latest: samples[len(samples)-1], daily: -1, atReset: -1}
	consumed := 0.0
	for index, sample := range samples {
		result.peak = max(result.peak, sample.Percent)
		if index == 0 {
			continue
		}
		// 上一个周期已经结束时，新周期从零开始计。平台可能晚一点才切换周期，所以还要看
		// 重置时间是否变了。
		before := samples[index-1]
		base := before.Percent
		if !before.ResetAt.IsZero() && !sample.At.Before(before.ResetAt) && !sample.ResetAt.Equal(before.ResetAt) {
			base = 0
		}
		consumed += max(0, sample.Percent-base)
	}
	latest := result.latest
	if covered := latest.At.Sub(samples[0].At); covered >= minCoverage {
		result.daily = consumed / (covered.Hours() / 24)
	}
	switch {
	case !forecast || !latest.ResetAt.After(now):
	case latest.Percent >= 100:
		result.exhaustedAt = latest.At
	case result.daily >= 0:
		result.atReset = latest.Percent + result.daily*latest.ResetAt.Sub(latest.At).Hours()/24
		if result.atReset >= 100 {
			days := (100 - latest.Percent) / result.daily
			result.exhaustedAt = latest.At.Add(time.Duration(days * 24 * float64(time.Hour)))
		}
	}
	return result
}

// linePath draws the highest sample of every step, so that short peaks stay
// visible, and always ends at the latest one. Longer gaps break the line.
func linePath(samples []model.UsageSample, start time.Time, step, gap time.Duration) string {
	var path strings.Builder
	var drawn time.Time
	draw := func(sample model.UsageSample) {
		x, y := int(sample.At.Sub(start).Minutes()), 100-sample.Percent
		if drawn.IsZero() || sample.At.Sub(drawn) > gap {
			fmt.Fprintf(&path, "M%d %.1fh0", x, y) // h0 让前后都断开的单个采样也能显示成一个点
		} else {
			fmt.Fprintf(&path, "L%d %.1f", x, y)
		}
		drawn = sample.At
	}
	for first := 0; first < len(samples); {
		highest, next := first, first+1
		for next < len(samples) && samples[next].At.Sub(start)/step == samples[first].At.Sub(start)/step {
			if samples[next].Percent >= samples[highest].Percent {
				highest = next
			}
			next++
		}
		draw(samples[highest])
		if next == len(samples) && highest != next-1 {
			draw(samples[next-1])
		}
		first = next
	}
	return path.String()
}
