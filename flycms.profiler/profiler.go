// Плагин «Отладка» (#58): страница в админке с историей последних запросов
// и настройками режима и панель в углу страниц, которую видит только
// владелец. Метрики собирает ядро; плагин читает их через api.Debug() и
// рисует. Нужен магазин v0.7.0 и новее (sdk.API.Debug) и право «Видеть
// метрики запросов» — владелец включает его на странице плагина.
//
// Данные не пишутся на диск и в базу: история живёт в памяти магазина и
// пропадает при перезапуске. Включайте режим на время диагностики — он сам
// выключится через час.
package profiler

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/orgflycms/sdk"
)

func Init(api sdk.API) error {
	api.Menu("Отладка", "/")
	api.Handle("GET /{$}", func(w http.ResponseWriter, r *http.Request) { show(api, w, r, "") })
	api.Handle("POST /settings", func(w http.ResponseWriter, r *http.Request) { settings(api, w, r) })
	api.Handle("POST /clear", func(w http.ResponseWriter, r *http.Request) {
		if err := api.Debug().Clear(r.Context()); err != nil {
			show(api, w, r, err.Error())
			return
		}
		http.Redirect(w, r, api.Path("/"), http.StatusSeeOther)
	})
	api.RegisterDebugPanel(panel)
	return nil
}

// settings — включить, выключить, сколько хранить, какую долю измерять.
// Источник POST ядро сверяет само (вся админка).
func settings(api sdk.API, w http.ResponseWriter, r *http.Request) {
	keep, _ := strconv.Atoi(r.FormValue("keep"))
	sample, _ := strconv.Atoi(r.FormValue("sample"))
	on := r.FormValue("enabled") == "1"
	st, err := api.Debug().SetSettings(r.Context(), on, keep, sample)
	if err != nil {
		show(api, w, r, err.Error())
		return
	}
	if on && !st.Enabled { // демо-стенд: ядро режим не включает
		show(api, w, r, "Режим отладки на этом магазине недоступен: он закрыт на демо-стенде")
		return
	}
	http.Redirect(w, r, api.Path("/"), http.StatusSeeOther)
}

// --- форматирование ---

func ms(d time.Duration) string {
	return fmt.Sprintf("%.1f мс", float64(d)/float64(time.Millisecond))
}

func size(n uint64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f МиБ", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f КиБ", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d Б", n)
}

// --- страница админки ---

type routeStat struct {
	Route         string
	N             int
	Avg, P95, Max string
}

type reqRow struct {
	When, Method, Path, Route          string
	Status                             int
	Total, Render, SQLTotal, Mem, Size string
	SQLCount                           int
	Top                                []sdk.DebugQuery
	TopMS                              []string
	Plugins                            []pluginRow
}

type pluginRow struct {
	Plugin, Kind, Name, Time string
	Calls                    int
}

func show(api sdk.API, w http.ResponseWriter, r *http.Request, errMsg string) {
	ctx := r.Context()
	d := api.Debug()
	st, err := d.Settings(ctx)
	if err != nil {
		// Нет права или режим недоступен (демо): объяснение вместо 500.
		api.Page(w, r, "Отладка", template.HTML(`<p class="notice" role="alert">`+template.HTMLEscapeString(err.Error())+`</p>`))
		return
	}
	filter := strings.TrimSpace(r.URL.Query().Get("path"))
	if len(filter) > 100 {
		filter = filter[:100]
	}
	hist, err := d.History(ctx, filter, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	data := map[string]any{
		"Error": errMsg, "S": st, "Filter": filter, "Total": len(hist),
		"Settings": api.Path("/settings"), "Clear": api.Path("/clear"), "Base": api.Path("/"),
		"Routes": routes(hist), "Slowest": slowest(hist),
	}
	if st.Enabled {
		data["Until"] = st.Until.Format("15:04")
	}
	rows := make([]reqRow, 0, 100)
	for i, q := range hist {
		if i == 100 { // страница — первые сто, остальное в фильтре
			break
		}
		rows = append(rows, toRow(q))
	}
	data["Rows"] = rows

	var b strings.Builder
	if err := pageTpl.Execute(&b, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	api.Page(w, r, "Отладка", template.HTML(b.String()))
}

func toRow(q sdk.DebugRequest) reqRow {
	row := reqRow{
		When: q.Time.Format("15:04:05"), Method: q.Method, Path: q.Path, Route: q.Route, Status: q.Status,
		Total: ms(q.Total), Render: ms(q.Render), SQLTotal: ms(q.SQLTotal), SQLCount: q.SQLCount,
		Mem: size(q.Alloc), Size: size(uint64(q.Bytes)), Top: q.TopSQL,
	}
	for _, t := range q.TopSQL {
		row.TopMS = append(row.TopMS, ms(t.Duration))
	}
	for _, p := range q.Plugins {
		row.Plugins = append(row.Plugins, pluginRow{Plugin: p.Plugin, Kind: kindTitle(p.Kind), Name: p.Name, Time: ms(p.Duration), Calls: p.Calls})
	}
	return row
}

func kindTitle(k string) string {
	switch k {
	case "page":
		return "страница"
	case "public":
		return "открытый адрес"
	case "cart":
		return "корзина"
	case "handler":
		return "оплата/доставка"
	case "sql":
		return "SQL"
	}
	return k
}

// slowest — десять самых долгих страниц из истории.
func slowest(h []sdk.DebugRequest) []reqRow {
	s := append([]sdk.DebugRequest(nil), h...)
	sort.Slice(s, func(i, j int) bool { return s[i].Total > s[j].Total })
	var out []reqRow
	for i, q := range s {
		if i == 10 {
			break
		}
		out = append(out, toRow(q))
	}
	return out
}

// routes — среднее, p95 и максимум по маршруту, от самого медленного по p95.
func routes(h []sdk.DebugRequest) []routeStat {
	by := map[string][]time.Duration{}
	for _, q := range h {
		name := q.Route
		if name == "" {
			name = q.Method + " " + q.Path
		}
		by[name] = append(by[name], q.Total)
	}
	var out []routeStat
	var p95s = map[string]time.Duration{}
	for name, ds := range by {
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		var sum time.Duration
		for _, d := range ds {
			sum += d
		}
		p := ds[(len(ds)*95+99)/100-1] // ближайший ранг
		p95s[name] = p
		out = append(out, routeStat{Route: name, N: len(ds), Avg: ms(sum / time.Duration(len(ds))), P95: ms(p), Max: ms(ds[len(ds)-1])})
	}
	sort.Slice(out, func(i, j int) bool {
		if p95s[out[i].Route] != p95s[out[j].Route] {
			return p95s[out[i].Route] > p95s[out[j].Route]
		}
		return out[i].Route < out[j].Route
	})
	if len(out) > 30 {
		out = out[:30]
	}
	return out
}

var pageTpl = template.Must(template.New("debug").Parse(`
<link rel="stylesheet" href="/static/css/debug.css">
<div class="card p-5 sm:p-6">
    <h2 class="text-[15px] font-semibold">Режим отладки</h2>
    <p class="notice mt-3">Включайте на время диагностики: режим замедляет страницы и сам выключится через час.
    Панель видите только вы, вошедший в админку; покупателям и гостям не отдаётся ни разметка, ни заголовки.
    История лежит в памяти магазина, на диск не пишется и пропадает при перезапуске.</p>
    {{if .Error}}<p role="alert" class="notice is-error mt-3">{{.Error}}</p>{{end}}
    <p class="mt-3">
        {{if .S.Enabled}}<strong>Включён</strong> до {{.Until}}.{{else}}<strong>Выключен.</strong>{{end}}
        В истории: {{.S.Stored}} из {{.S.Keep}}.
    </p>
    <form method="post" action="{{.Settings}}" class="mt-4 grid gap-4 sm:grid-cols-[1fr_1fr_auto_auto] sm:items-end">
        <label class="field"><span class="label">Сколько запросов хранить (10–1000)</span>
            <input name="keep" class="input" inputmode="numeric" value="{{.S.Keep}}"></label>
        <label class="field"><span class="label">Измерять, % запросов</span>
            <select name="sample" class="input">
                <option value="100"{{if eq .S.Sample 100}} selected{{end}}>100 % — каждый</option>
                <option value="10"{{if eq .S.Sample 10}} selected{{end}}>10 % — каждый десятый</option>
            </select></label>
        <button type="submit" name="enabled" value="1" class="btn">{{if .S.Enabled}}Продлить на час{{else}}Включить{{end}}</button>
        <button type="submit" name="enabled" value="0" class="btn-ghost">Выключить</button>
    </form>
</div>

<div class="card mt-5 overflow-x-auto">
    <h2 class="dbg-title text-[15px] font-semibold">Маршруты</h2>
    <table class="data-table">
        <thead><tr><th>Маршрут</th><th>Запросов</th><th>Среднее</th><th>p95</th><th>Максимум</th></tr></thead>
        <tbody>
        {{range .Routes}}<tr><td class="td-strong font-mono">{{.Route}}</td><td class="td-num">{{.N}}</td><td class="td-num">{{.Avg}}</td><td class="td-num">{{.P95}}</td><td class="td-num">{{.Max}}</td></tr>
        {{else}}<tr><td colspan="5" class="text-muted">Пока пусто: включите режим и откройте страницы магазина</td></tr>{{end}}
        </tbody>
    </table>
</div>

<div class="card mt-5 overflow-x-auto">
    <h2 class="dbg-title text-[15px] font-semibold">Самые медленные</h2>
    <table class="data-table">
        <thead><tr><th>Путь</th><th>Статус</th><th>Всего</th><th>Шаблон</th><th>SQL</th></tr></thead>
        <tbody>
        {{range .Slowest}}<tr><td class="font-mono">{{.Method}} {{.Path}}</td><td class="td-num">{{.Status}}</td><td class="td-num">{{.Total}}</td><td class="td-num">{{.Render}}</td><td class="td-num">{{.SQLCount}} / {{.SQLTotal}}</td></tr>
        {{else}}<tr><td colspan="5" class="text-muted">Нет данных</td></tr>{{end}}
        </tbody>
    </table>
</div>

<div class="card mt-5 p-5 sm:p-6">
    <h2 class="text-[15px] font-semibold">История ({{.Total}})</h2>
    <form method="get" action="{{.Base}}" class="dbg-filter mt-3">
        <input name="path" class="input" placeholder="Часть пути: /p/ или /admin/orders" value="{{.Filter}}" maxlength="100">
        <button type="submit" class="btn-ghost">Найти</button>
    </form>
    <div class="dbg-list mt-4">
    {{range .Rows}}
        <details class="dbg-item">
            <summary class="font-mono">{{.When}} {{.Method}} {{.Path}} — {{.Status}}, {{.Total}}, SQL {{.SQLCount}} ({{.SQLTotal}})</summary>
            <p class="mt-3">Маршрут {{.Route}}. Шаблон {{.Render}}, ответ {{.Size}}, выделено памяти ≈{{.Mem}}.</p>
            {{if .Top}}<table class="data-table mt-3"><thead><tr><th>Самые долгие запросы</th><th>Время</th></tr></thead><tbody>
                {{$ms := .TopMS}}{{range $i, $q := .Top}}<tr><td class="font-mono dbg-sql">{{$q.SQL}}</td><td class="td-num">{{index $ms $i}}</td></tr>{{end}}
            </tbody></table>{{end}}
        </details>
    {{else}}<p class="text-muted">Пока пусто</p>{{end}}
    </div>
    <form method="post" action="{{.Clear}}" class="mt-4"><button type="submit" class="btn-danger">Очистить историю</button></form>
</div>
`))

// --- панель ---

// panel — разметка в углу страницы: сворачивается нативным <details>, без
// скриптов и style (CSP). Классы dbg-* и стили подключает ядро.
func panel(ctx context.Context, q sdk.DebugRequest, st sdk.DebugSettings) template.HTML {
	var b strings.Builder
	if err := panelTpl.Execute(&b, map[string]any{
		"Q": toRow(q), "Hist": st.Stored, "Keep": st.Keep, "Sample": st.Sample,
		"Pool": q.Pool, "Heap": size(q.HeapInUse), "Goroutines": q.Goroutines,
		"Slowest": ms(q.Slowest),
	}); err != nil {
		return ""
	}
	return template.HTML(b.String())
}

var panelTpl = template.Must(template.New("panel").Parse(`<details class="dbg-panel">
<summary>{{.Q.Total}} · SQL {{.Q.SQLCount}}</summary>
<div class="dbg-body">
<p><b>{{.Q.Method}} {{.Q.Path}}</b> — {{.Q.Status}}, {{.Q.Size}}</p>
<p>Всего {{.Q.Total}}, шаблон {{.Q.Render}}</p>
<p>База: {{.Q.SQLCount}} запросов, {{.Q.SQLTotal}}, самый долгий {{.Slowest}}</p>
{{range $i, $q := .Q.Top}}<p class="dbg-sql">{{$q.SQL}} — {{index $.Q.TopMS $i}}</p>{{end}}
{{range .Q.Plugins}}<p>Плагин {{.Plugin}} · {{.Kind}}{{if .Name}} {{.Name}}{{end}}: {{.Calls}} × {{.Time}}</p>{{end}}
<p>Память: запрос ≈{{.Q.Mem}}, куча {{.Heap}}, горутин {{.Goroutines}}</p>
<p>База (пул): открыто {{.Pool.Open}}, занято {{.Pool.InUse}}, ждут {{.Pool.Waiting}}</p>
<p>Выборка {{.Sample}} %, в истории {{.Hist}} из {{.Keep}}</p>
</div>
</details>`))
