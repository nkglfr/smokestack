package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"
)

type API struct {
	store   *Store
	archive *Archive
	fed     *Federation
	token   string
	probeID int64
	limiter *attemptLimiter
	i18n    *I18n
	alerter *Alerter
	// probeInProcess : sonde embarquee, donc son journal est ici aussi.
	probeInProcess bool
	asn            *ASNService
	upd            *Updater
	writer         *Writer
	probeMode      string
	certs          *CertWatcher

	setupMu   sync.Mutex
	setupCode string
	setupFile string

	streams liveStreams
	feeds   feedCache
}

// liveStreams bounds the SSE endpoint. Each stream holds a goroutine and a
// poll of its own for as long as the client keeps it open, and nothing in
// the interface this binary serves opens one — so what it bounds is a
// third-party consumer, and an unbounded number of long-lived connections on
// an endpoint nobody is watching is a cheap way to use a process up.
//
// Per address as well as in total, because a single global ceiling is itself
// a denial of service: one client opening the maximum takes the endpoint
// away from everybody else. The request rate limit does not cover this — it
// counts requests, and these are connections held open.
type liveStreams struct {
	mu    sync.Mutex
	total int
	per   map[string]int
}

const (
	maxLiveTotal   = 256
	maxLivePerAddr = 4
)

func (l *liveStreams) take(addr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= maxLiveTotal || l.per[addr] >= maxLivePerAddr {
		return false
	}
	if l.per == nil {
		l.per = map[string]int{}
	}
	l.per[addr]++
	l.total++
	return true
}

func (l *liveStreams) done(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total > 0 {
		l.total--
	}
	// Removed rather than decremented to zero: a counter per address ever
	// seen is a slower version of the problem this is here to prevent.
	if l.per[addr] <= 1 {
		delete(l.per, addr)
	} else {
		l.per[addr]--
	}
}

func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /api/v1/tree", a.tree)
	mux.HandleFunc("GET /api/v1/series", a.series)
	mux.HandleFunc("GET /api/v1/charts", a.charts)
	mux.HandleFunc("GET /api/v1/events", a.events)
	mux.HandleFunc("GET /api/v1/availability", a.availability)
	mux.HandleFunc("GET /api/v1/instance", a.instanceGet)
	mux.HandleFunc("GET /api/v1/live", a.live)
	mux.HandleFunc("GET /api/v1/site", a.siteGet)
	mux.HandleFunc("POST /api/v1/ingest", a.ingest)

	mux.HandleFunc("PUT /api/v1/admin/site", a.auth(a.sitePut))

	mux.HandleFunc("GET /api/v1/admin/storage", a.auth(a.storageGet))
	mux.HandleFunc("PUT /api/v1/admin/storage", a.auth(a.storagePut))
	mux.HandleFunc("GET /api/v1/admin/container", a.auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, containerStatus())
	}))
	mux.HandleFunc("GET /api/v1/admin/targets", a.auth(a.targetsGet))
	mux.HandleFunc("POST /api/v1/admin/targets", a.auth(a.targetsPost))
	mux.HandleFunc("GET /api/v1/admin/targets/archived", a.auth(a.targetsArchived))
	mux.HandleFunc("PATCH /api/v1/admin/targets/{id}", a.auth(a.targetsPatch))
	mux.HandleFunc("DELETE /api/v1/admin/targets/{id}", a.auth(a.targetsDelete))
	mux.HandleFunc("POST /api/v1/admin/targets/{id}/check", a.auth(a.targetsCheck))
	mux.HandleFunc("POST /api/v1/admin/targets/{id}/twin", a.auth(a.targetsTwin))
	mux.HandleFunc("GET /api/v1/admin/channels", a.need(RoleAdmin, a.channelsGet))
	mux.HandleFunc("PUT /api/v1/admin/channels", a.need(RoleAdmin, a.channelsPut))
	mux.HandleFunc("POST /api/v1/admin/channels/test", a.need(RoleAdmin, a.channelsTest))
	mux.HandleFunc("GET /api/v1/admin/retention", a.need(RoleAdmin, a.retentionGet))
	mux.HandleFunc("POST /api/v1/admin/retention/preview", a.need(RoleAdmin, a.retentionPreview))
	mux.HandleFunc("PUT /api/v1/admin/retention", a.need(RoleAdmin, a.retentionPut))
	mux.HandleFunc("GET /api/v1/admin/alerts", a.need(RoleAdmin, a.alertsGet))
	mux.HandleFunc("PUT /api/v1/admin/alerts", a.need(RoleAdmin, a.alertsPut))
	// Enrolling a probe hands out a credential that may write into the
	// public graphs, so it sits at admin and not at editor, next to the
	// notification channels rather than next to the targets.
	mux.HandleFunc("GET /api/v1/admin/probes", a.need(RoleAdmin, a.probesGet))
	mux.HandleFunc("POST /api/v1/admin/probes", a.need(RoleAdmin, a.probesPost))
	mux.HandleFunc("PATCH /api/v1/admin/probes/{id}", a.need(RoleAdmin, a.probesPatch))
	mux.HandleFunc("GET /api/v1/probes", a.probesPublic)
	mux.HandleFunc("PUT /api/v1/admin/targets/{id}/primary", a.need(RoleAdmin, a.targetPrimaryPut))
	mux.HandleFunc("GET /api/v1/admin/targets/{id}/backups", a.need(RoleAdmin, a.targetBackupsGet))
	mux.HandleFunc("PUT /api/v1/admin/targets/{id}/backups", a.need(RoleAdmin, a.targetBackupsPut))
	mux.HandleFunc("GET /api/v1/admin/probes/{id}/targets", a.need(RoleAdmin, a.probeTargetsGet))
	mux.HandleFunc("PUT /api/v1/admin/probes/{id}/targets", a.need(RoleAdmin, a.probeTargetsPut))
	mux.HandleFunc("POST /api/v1/admin/probes/{id}/token", a.need(RoleAdmin, a.probeTokenPost))
	mux.HandleFunc("DELETE /api/v1/admin/probes/{id}/token", a.need(RoleAdmin, a.probeTokenDelete))
	mux.HandleFunc("POST /api/v1/admin/categories", a.auth(a.categoriesPost))
	mux.HandleFunc("PATCH /api/v1/admin/categories/{id}", a.auth(a.categoriesPatch))
	mux.HandleFunc("GET /api/v1/admin/categories/{id}/params", a.auth(a.categoryParamsGet))
	mux.HandleFunc("PUT /api/v1/admin/categories/{id}/params", a.auth(a.categoryParamsPut))
	mux.HandleFunc("POST /api/v1/admin/categories/{id}/retention/preview", a.need(RoleAdmin, a.categoryRetention))
	mux.HandleFunc("PUT /api/v1/admin/categories/{id}/retention", a.need(RoleAdmin, a.categoryRetention))
	mux.HandleFunc("POST /api/v1/admin/categories/{id}/reset", a.auth(a.categoryReset))
	mux.HandleFunc("POST /api/v1/admin/categories/{id}/move", a.auth(a.categoriesMove))
	mux.HandleFunc("DELETE /api/v1/admin/categories/{id}", a.auth(a.categoriesDelete))
	mux.HandleFunc("POST /api/v1/admin/events", a.auth(a.eventsPost))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	if err := enc.Encode(v); err != nil {
		log.Printf("encode: %v", err)
	}
}

// The two shapes an answer takes in front of a shared cache, in one place
// because getting them right endpoint by endpoint is how two of them came to
// be wrong at once.
//
// cacheByCaller is for an answer whose body depends on who asked — a list an
// operator sees in full and a visitor sees part of. A cache in front of an
// instance keys on the URL, so it has to be told that these are two answers
// and that one of them is not for sharing.
func (a *API) cacheByCaller(w http.ResponseWriter, r *http.Request, maxAge int) {
	cacheByViewer(w, a.authenticated(r), maxAge)
}

// cacheByViewer is the same rule where the caller has already worked out
// whether this viewer is privileged — a share link grants more than being
// anonymous but less than being signed in, and only the handler knows.
func cacheByViewer(w http.ResponseWriter, privileged bool, maxAge int) {
	w.Header().Set("Vary", "Cookie, Authorization")
	if privileged {
		cachePrivate(w)
	} else {
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", maxAge))
	}
}

// cachePrivate is for an answer about something a visitor may not read. It
// covers the 404 as well as the answer: a 404 is cacheable by default, so a
// visitor's "target not found" could be kept and handed back to the operator
// whose target it is.
//
// Note that it is the target's visibility that decides, not the caller's: a
// series or an availability figure reads the same for everyone who may see
// it, so a public target keeps a plain public directive and needs no Vary.
// That is deliberate — Vary on a public page behind a CDN means one cache
// entry per visitor, which is the cache turned off on the pages that need it
// most during an incident.
func cachePrivate(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// parseTime accepte un epoch en secondes, une date RFC3339, ou une
// expression relative du type now-3h / now-45d. C'est ce qui rend les
// permaliens lisibles et partageables.
func parseTime(s string, def int64) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	// "-30h" is a shorthand for "now-30h".
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		s = "now" + s
	}
	if strings.HasPrefix(s, "now") {
		rest := strings.TrimPrefix(s, "now")
		if rest == "" {
			return time.Now().Unix()
		}
		sign := int64(1)
		if rest[0] == '-' {
			sign = -1
		} else if rest[0] != '+' {
			return def
		}
		rest = rest[1:]
		if len(rest) < 2 {
			return def
		}
		n, err := strconv.ParseInt(rest[:len(rest)-1], 10, 64)
		if err != nil {
			return def
		}
		var unit int64
		switch rest[len(rest)-1] {
		case 's':
			unit = 1
		case 'm':
			unit = 60
		case 'h':
			unit = 3600
		case 'd':
			unit = 86400
		case 'w':
			unit = 7 * 86400
		case 'y':
			unit = 365 * 86400
		default:
			return def
		}
		return time.Now().Unix() + sign*n*unit
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		if v > 1e12 { // millisecondes
			v /= 1000
		}
		return v
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix()
	}
	return def
}

// authenticated reports whether the request comes from the API token, an API
// key or a valid back-office session. Private targets are only ever served to
// these.
func (a *API) authenticated(r *http.Request) bool {
	if a.bearerUser(r) != nil {
		return true
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	_, err = a.store.Session(c.Value)
	return err == nil
}

// publicIDs is the set of targets an anonymous visitor may see. Rebuilt
// only when targets or categories change.
var publicIDs struct {
	sync.Mutex
	gen int64
	set map[int64]bool
	ok  bool
}

func (a *API) publicTargetIDs() map[int64]bool {
	gen := a.store.gen.Load()
	publicIDs.Lock()
	defer publicIDs.Unlock()
	if publicIDs.ok && publicIDs.gen == gen {
		return publicIDs.set
	}
	set := map[int64]bool{}
	if cats, err := a.store.Tree(true); err == nil {
		for _, c := range cats {
			for _, t := range c.Targets {
				set[t.ID] = true
			}
		}
		publicIDs.set, publicIDs.gen, publicIDs.ok = set, gen, true
	}
	return set
}

// L'arbre public change rarement : il est servi depuis la memoire et
// recalcule seulement apres une modification de cible ou de categorie
// (ou au plus tard toutes les 60 s).
var treeCache struct {
	sync.Mutex
	gen  int64
	at   time.Time
	data []byte
}

func (a *API) tree(w http.ResponseWriter, r *http.Request) {
	publicOnly := !a.authenticated(r)
	if !publicOnly {
		cats, err := a.store.Tree(false)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		// Every target, private ones included. This branch returned before
		// the directive at the end of the function was set, so it carried
		// none at all — and a 200 with no directive is cacheable by
		// heuristic, which is the worst of the three possibilities.
		a.cacheByCaller(w, r, 30)
		writeJSON(w, cats)
		return
	}
	gen := a.store.gen.Load()
	treeCache.Lock()
	if treeCache.data == nil || treeCache.gen != gen || time.Since(treeCache.at) > time.Minute {
		cats, err := a.store.Tree(true)
		if err != nil {
			treeCache.Unlock()
			writeErr(w, 500, err.Error())
			return
		}
		b, _ := json.Marshal(cats)
		treeCache.data, treeCache.gen, treeCache.at = b, gen, time.Now()
	}
	b := treeCache.data
	treeCache.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	a.cacheByCaller(w, r, 30)
	w.Write(b)
}

func (a *API) series(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	targetID, err := strconv.ParseInt(q.Get("target"), 10, 64)
	if err != nil {
		writeErr(w, 400, "missing target parameter")
		return
	}
	probeID, probePriv := a.resolveProbe(r, a.probeID)
	now := time.Now().Unix()
	from := parseTime(q.Get("from"), now-3*3600)
	to := parseTime(q.Get("to"), now)
	if to <= from {
		writeErr(w, 400, "the requested time window is empty")
		return
	}

	// La visibilite de la cible est verifiee avant toute lecture ou
	// reponse depuis le cache.
	// A share token opens exactly one target, and only for reading.
	shared, hasShare := a.shareGrant(r)
	t, terr := a.store.TargetByID(targetID)
	if terr != nil ||
		(!t.Public && !a.authenticated(r) && !(hasShare && shared == targetID)) {
		cachePrivate(w)
		writeErr(w, 404, "target not found")
		return
	}
	points, _ := strconv.Atoi(q.Get("points"))
	if points < 0 || points > 5000 {
		points = 0
	}
	// Rounding the window to the resolution's step: two visitors looking at
	// the same graph a few seconds apart share one cache entry.
	//
	// The same decision as the one Series will make, age included. Rounding
	// to a step finer than the tier actually served would quantise to 30 s a
	// window answered from hourly buckets, which costs nothing in
	// correctness — the key carries from and to — and quietly spends the
	// cache on entries nobody hits twice.
	retention := a.store.RetentionConfig()
	_, step := retention.pickTableFrom(from, to, now)
	quant := step
	if quant < 30 {
		quant = 30
	}
	from, to = from-from%quant, to-to%quant+quant
	key := fmt.Sprintf("%d|%d|%d|%d|%d", targetID, probeID, from, to, points)
	s := seriesCache.get(key)
	if s == nil {
		select {
		case seriesSlots <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		var err error
		s, err = a.store.seriesWithRetention(targetID, probeID, from, to, points, retention, now)
		<-seriesSlots
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		ttl := time.Duration(min(max(quant, 15), 300)) * time.Second
		seriesCache.put(key, s, ttl)
	}
	// Le cache suit la granularite : inutile de revalider plus souvent
	// que le pas de la serie.
	maxAge := s.StepS
	if maxAge <= 0 {
		maxAge = 15
	}
	if maxAge > 300 {
		maxAge = 300
	}
	// A target that is not public is reachable here only by an operator or a
	// share link, and this line used to announce its measurements as
	// publicly cacheable with no Vary — so a shared cache could keep them
	// and hand them to the next visitor who asked for the same URL.
	// probePriv: the answer used a privilege the next visitor does not have,
	// so this URL's one shared cache entry must not be filled with it.
	if t.Public && !probePriv {
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", maxAge))
	} else {
		cachePrivate(w)
	}
	writeJSON(w, s)
}

func (a *API) charts(w http.ResponseWriter, r *http.Request) {
	now := time.Now().Unix()
	from := parseTime(r.URL.Query().Get("from"), now-24*3600)
	to := parseTime(r.URL.Query().Get("to"), now)
	rows, err := a.store.Charts(from, to, 20)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !a.authenticated(r) {
		visible := a.publicTargetIDs()
		kept := rows[:0]
		for _, row := range rows {
			if visible[row.TargetID] {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	// An operator gets every target here and a visitor the public ones, and
	// this carried no directive either way.
	a.cacheByCaller(w, r, 30)
	writeJSON(w, rows)
}

type Event struct {
	ID      int64  `json:"id"`
	TSStart int64  `json:"ts_start"`
	TSEnd   *int64 `json:"ts_end"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Body    string `json:"body"`
}

// targetByIDOrSlug accepts either form, because a page holds the numeric
// identifier while a hand-written URL carries the slug.
func (a *API) targetByIDOrSlug(q string) (*Target, error) {
	if id, err := strconv.ParseInt(q, 10, 64); err == nil {
		return a.store.TargetByID(id)
	}
	return a.store.TargetBySlug(q)
}

// events serves the annotations drawn on a graph. Without a target it
// returns only what concerns the whole instance; with one it adds that
// target's own events and no other's. A route change is a fact about one
// path, between this instance and one destination, so it belongs to that
// target's page and would be misleading anywhere else.
func (a *API) events(w http.ResponseWriter, r *http.Request) {
	now := time.Now().Unix()
	from := parseTime(r.URL.Query().Get("from"), now-7*86400)
	to := parseTime(r.URL.Query().Get("to"), now)

	where := `public=1 AND ts_start<=? AND (ts_end IS NULL OR ts_end>=?)`
	args := []any{to, from}
	if q := r.URL.Query().Get("target"); q != "" {
		t, err := a.targetByIDOrSlug(q)
		if err != nil {
			writeErr(w, 404, "target not found")
			return
		}
		where += ` AND (scope='global' OR (scope='target' AND scope_id=?))`
		args = append(args, t.ID)
	} else {
		where += ` AND scope='global'`
	}
	rows, err := a.store.cfg.Query(
		`SELECT id,ts_start,ts_end,kind,title,COALESCE(body,'')
		   FROM events WHERE `+where+` ORDER BY ts_start`, args...)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var end *int64
		if err := rows.Scan(&e.ID, &e.TSStart, &end, &e.Kind, &e.Title, &e.Body); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		e.TSEnd = end
		out = append(out, e)
	}
	writeJSON(w, out)
}

func (a *API) eventsPost(w http.ResponseWriter, r *http.Request) {
	var e Event
	if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if e.TSStart == 0 {
		e.TSStart = time.Now().Unix()
	}
	if e.Kind == "" {
		e.Kind = "incident"
	}
	res, err := a.store.cfg.Exec(
		`INSERT INTO events(ts_start,ts_end,kind,title,body) VALUES(?,?,?,?,?)`,
		e.TSStart, e.TSEnd, e.Kind, e.Title, e.Body)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	e.ID, _ = res.LastInsertId()
	writeJSON(w, e)
}

// liveEvery is how often the live stream sends, and re-checks its caller.
var liveEvery = 5 * time.Second

// live pousse le dernier point de chaque cible en SSE. Le client
// n'a donc jamais besoin de recharger une serie entiere pour rester
// a jour.
func (a *API) live(w http.ResponseWriter, r *http.Request) {
	addr := clientIP(r)
	if !a.streams.take(addr) {
		w.Header().Set("Retry-After", "10")
		cachePrivate(w)
		writeErr(w, http.StatusServiceUnavailable, "too many live streams")
		return
	}
	defer a.streams.done(addr)
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Private targets are left out unless the caller is authenticated, and
	// from the first tick after a revoked key or a closed session.
	privileged := a.authenticated(r)
	var visible map[int64]bool
	if !privileged {
		visible = a.publicTargetIDs()
	}
	tick := time.NewTicker(liveEvery)
	defer tick.Stop()
	for {
		rows, err := a.store.Live()
		if err == nil {
			if visible != nil {
				kept := rows[:0]
				for _, row := range rows {
					if visible[row.TargetID] {
						kept = append(kept, row)
					}
				}
				rows = kept
			}
			b, _ := json.Marshal(rows)
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
		if privileged && !a.authenticated(r) {
			privileged, visible = false, a.publicTargetIDs()
		}
	}
}

// What one batch of measurements may weigh, on either road in: the Unix
// socket the local probe uses and the HTTP endpoint a remote one would.
// Two different ceilings for the same payload is a difference nobody would
// discover until a flush the socket accepts is refused over HTTP.
//
// A probe that accumulated a backlog while the service was restarting must
// chunk below maxIngestBatch rather than flush it in one piece.
const (
	maxIngestBytes int64 = 64 << 20
	maxIngestBatch       = 20000
)

type ingestBody struct {
	Probe string        `json:"probe"`
	Seq   int64         `json:"seq"`
	Batch []Measurement `json:"batch"`
}

func (a *API) ingest(w http.ResponseWriter, r *http.Request) {
	// The token is read before the body, not after. A probe without one can
	// send nothing, so there is no reason to parse megabytes of JSON from a
	// caller that is going to be refused — and this endpoint is reachable
	// from anywhere, unlike the Unix socket the local probe uses. Reported
	// by @Kofysh in #89.
	auth := r.Header.Get("Authorization")
	tok := strings.TrimPrefix(auth, "Bearer ")
	if !strings.HasPrefix(auth, "Bearer ") || tok == "" {
		writeErr(w, http.StatusUnauthorized, "a probe token is required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxIngestBytes)
	var body ingestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(body.Batch) > maxIngestBatch {
		writeErr(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("%d measurements in one batch, the limit is %d: send them in chunks",
				len(body.Batch), maxIngestBatch))
		return
	}
	var id int64
	var hash string
	err := a.store.cfg.QueryRow(
		`SELECT id, COALESCE(token_hash,'') FROM probes WHERE slug=? AND enabled=1`,
		body.Probe).Scan(&id, &hash)
	if err != nil {
		writeErr(w, 404, "unknown probe")
		return
	}
	// Une sonde sans jeton ne peut rien envoyer par HTTP : sans cette
	// regle, n'importe qui pourrait injecter de fausses mesures dans les
	// graphes publics. La sonde locale passe par le socket Unix.
	if hash == "" || tok == "" ||
		subtle.ConstantTimeCompare([]byte(hashToken(tok)), []byte(hash)) != 1 {
		writeErr(w, 401, "invalid probe token")
		return
	}
	// The same assignment that bounds what this probe may read bounds what it
	// may write. Restricting one without the other would leave the
	// restriction decorative: a probe could still move any graph by naming
	// the target it wanted.
	// nil means this probe may measure everything, which is not the same as
	// an empty set. Reading one as the other would either refuse every
	// measurement or accept every one of them.
	allowed, err := a.store.ProbeAllowedTargets(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	n, refused := 0, 0
	for _, m := range body.Batch {
		if allowed != nil && !allowed[m.TargetID] {
			refused++
			continue
		}
		m.ProbeID = id
		a.writer.Submit(m, "")
		n++
	}
	a.store.SeenProbeFrom(id, clientIP(r))
	writeJSON(w, map[string]any{"ack_seq": body.Seq, "accepted": n, "refused": refused})
}

// -------------------------------------------------------------- admin

func (a *API) storageGet(w http.ResponseWriter, r *http.Request) {
	cfg := a.archive.Config()
	// Les secrets ne ressortent jamais de l'API.
	cfg.S3.SecretKey = ""
	writeJSON(w, map[string]any{"config": cfg, "report": a.archive.Report()})
}

func (a *API) storagePut(w http.ResponseWriter, r *http.Request) {
	var c StorageConfig
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if c.Mode != "s3" && c.Mode != "local" && c.Mode != "hybrid" {
		writeErr(w, 400, "mode must be s3, local or hybrid")
		return
	}
	if c.S3.SecretKey == "" {
		c.S3.SecretKey = a.archive.Config().S3.SecretKey
	}
	b, _ := json.Marshal(c)
	if err := a.store.SetSetting("storage", string(b)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.archive.SetConfig(c)
	c.S3.SecretKey = ""
	writeJSON(w, c)
}

// targetsGet lists the targets, each with the reason it could not be
// measured if there is one: showing 100 % loss without a reason leaves the
// operator guessing between filtering, a missing IPv6 stack and a bad name.
func (a *API) targetsGet(w http.ResponseWriter, r *http.Request) {
	ts, err := a.store.ActiveTargets()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// A temporary double-check target is not one of this instance's
	// targets: it belongs to a peer's request and appears on the
	// double-check page, with the AS that asked for it, not here.
	kept := make([]*Target, 0, len(ts))
	for _, t := range ts {
		if t.DCCheck == "" {
			kept = append(kept, t)
		}
	}
	ts = kept
	errs := a.store.TargetErrors()
	addrs := a.store.TargetAddresses(time.Now().Unix() - 24*3600)
	type targetWithError struct {
		*Target
		LastError   string   `json:"last_error,omitempty"`
		LastErrorTS int64    `json:"last_error_ts,omitempty"`
		Addresses   []string `json:"addresses,omitempty"`
		// For a target that states no family: the one its measurements
		// actually used, and whether they mixed the two.
		MeasuredFamily int  `json:"measured_family,omitempty"`
		MixedFamily    bool `json:"mixed_family,omitempty"`
	}
	out := make([]targetWithError, 0, len(ts))
	for _, t := range ts {
		row := targetWithError{Target: t, Addresses: addrs[t.ID]}
		if t.Family == 0 {
			row.MeasuredFamily, row.MixedFamily = familyOfAddresses(addrs[t.ID])
		}
		if e, ok := errs[t.ID]; ok {
			row.LastError, row.LastErrorTS = e.Err, e.TS
		}
		out = append(out, row)
	}
	writeJSON(w, out)
}

func (a *API) targetsPost(w http.ResponseWriter, r *http.Request) {
	t := &Target{Proto: "icmp", IntervalS: 60, Packets: 20,
		SpacingMs: 500, TimeoutMs: 2000, Public: true, Enabled: true}
	t.Public = true
	if err := json.NewDecoder(r.Body).Decode(t); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if t.Host == "" || t.Title == "" || t.CategoryID == 0 {
		writeErr(w, 400, "title, host and category_id are required")
		return
	}
	// The slug is the address of the public page. Derived from the title
	// when the caller does not give one, and made free rather than refused:
	// two targets may legitimately be called the same thing, and a database
	// constraint is not an answer an operator can act on.
	if t.Slug == "" {
		t.Slug = slugify(t.Title)
	} else {
		t.Slug = slugify(t.Slug)
	}
	t.Slug = a.store.freeSlug(t.CategoryID, t.Slug, 0)
	id, err := a.store.CreateTarget(t)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	t.ID = id
	// Measure it right away instead of waiting a whole interval.
	checkRequests.Push(id)
	writeJSON(w, t)
}

func (a *API) targetsDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	// Deleting archives: the history stays, the name becomes free again.
	// "?purge=1" removes an already archived target and its measurements.
	if r.URL.Query().Get("purge") != "" {
		if err := a.store.PurgeTarget(id); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := a.store.ArchiveTarget(id); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	go ovCache.build()
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) categoriesPost(w http.ResponseWriter, r *http.Request) {
	var c Category
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if c.Slug == "" || c.MenuFR == "" {
		writeErr(w, 400, "slug and menu_fr are required")
		return
	}
	if c.MenuEN == "" {
		c.MenuEN = c.MenuFR
	}
	id, err := a.store.CreateCategory(c.Slug, c.MenuFR, c.MenuEN, true)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	c.ID = id
	writeJSON(w, c)
}

// probeStatus expose l'etat de la chaine de mesure : file d'ecriture,
// mesures ecartees, duree du calcul de la vue d'ensemble.
func (a *API) probeStatus(w http.ResponseWriter, r *http.Request, u *User) {
	var seen *int64
	a.store.cfg.QueryRow(`SELECT last_seen_at FROM probes WHERE id=?`, a.probeID).Scan(&seen)
	writeJSON(w, map[string]any{
		"mode": a.probeMode, "last_seen_at": seen,
		"writer":            a.writer.Stats(),
		"overview_build_ms": ovCache.lastMs.Load(),
		"overview_builds":   ovCache.builds.Load(),
	})
}

// targetsPatch updates an existing target. Only the fields present in the
// body change; "public": false keeps a target out of the public site while
// it keeps being measured.
// targetsTwin measures the same service in the other address family, as a
// target of its own. IPv4 and IPv6 cross different networks, so they are
// two series to compare, never one series to average.
func (a *API) targetsTwin(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	twin, err := a.store.CreateTwin(id)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, map[string]any{"target": twin,
		"note": fmt.Sprintf("%s now measures this over IPv%d", twin.Slug, twin.Family)})
}

func (a *API) targetsPatch(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	t, err := a.store.TargetByID(id)
	if err != nil {
		writeErr(w, 404, "target not found")
		return
	}
	// The JSON tags matter: without them "category_id", "interval_s",
	// "spacing_ms" and "timeout_ms" would never be decoded, and editing
	// those fields would silently do nothing.
	var in struct {
		CategoryID *int64  `json:"category_id"`
		Title      *string `json:"title"`
		Host       *string `json:"host"`
		Proto      *string `json:"proto"`
		Family     *int    `json:"family"`
		Port       *int    `json:"port"`
		IntervalS  *int64  `json:"interval_s"`
		Packets    *int    `json:"packets"`
		SpacingMs  *int    `json:"spacing_ms"`
		TimeoutMs  *int    `json:"timeout_ms"`
		PinIP      *string `json:"pin_ip"`
		AlertsOff  *bool   `json:"alerts_off"`
		TraceHours *int    `json:"trace_hours"`
		HideHost   *bool   `json:"hide_host"`
		KeepDays   *int    `json:"keep_days"`
		Public     *bool   `json:"public"`
		Enabled    *bool   `json:"enabled"`
		// Slug : l'adresse de la page publique. Modifiable, mais jamais
		// deduite d'un renommage : une URL publiee ne change pas dans le dos
		// de ceux qui l'ont mise dans un ticket.
		Slug *string `json:"slug"`
		// Seuils propres a la cible. 0 remet la valeur de l'instance.
		LossWarn   *float64 `json:"loss_warn"`
		LossCrit   *float64 `json:"loss_crit"`
		LatFactor  *float64 `json:"lat_factor"`
		CertOff    *bool    `json:"cert_off"`
		DNSName    *string  `json:"dns_name"`
		DNSType    *string  `json:"dns_type"`
		HTTPPath   *string  `json:"http_path"`
		HTTPScheme *string  `json:"http_scheme"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&t.Title, in.Title)
	set(&t.Host, in.Host)
	set(&t.Proto, in.Proto)
	set(&t.DNSName, in.DNSName)
	set(&t.DNSType, in.DNSType)
	set(&t.HTTPPath, in.HTTPPath)
	set(&t.HTTPScheme, in.HTTPScheme)
	if in.Slug != nil {
		want := slugify(*in.Slug)
		if want == "" {
			writeErr(w, 400, "the public address cannot be empty")
			return
		}
		if other, taken := a.store.SlugTaken(t.CategoryID, want, t.ID); taken {
			writeErr(w, 400, fmt.Sprintf(
				"/t/%s is already the address of %q: give this one another address",
				want, other))
			return
		}
		t.Slug = want
	}
	// The category and the TCP port are editable too: a target often moves
	// from one category to another, and a TCP target changes port.
	if in.CategoryID != nil {
		t.CategoryID = *in.CategoryID
	}
	if in.Port != nil {
		t.Port = *in.Port
	}
	if in.PinIP != nil {
		v := strings.TrimSpace(*in.PinIP)
		if v != "" && net.ParseIP(v) == nil {
			writeErr(w, 400, "pin_ip must be an IP address")
			return
		}
		t.PinIP = v
	}
	if in.Family != nil {
		t.Family = *in.Family
	}
	if in.Packets != nil {
		t.Packets = *in.Packets
	}
	if in.IntervalS != nil {
		t.IntervalS = *in.IntervalS
	}
	if in.SpacingMs != nil {
		t.SpacingMs = *in.SpacingMs
	}
	if in.TimeoutMs != nil {
		t.TimeoutMs = *in.TimeoutMs
	}
	if in.AlertsOff != nil {
		t.AlertsOff = *in.AlertsOff
	}
	// checkTarget validates the three together, so they are only copied here.
	if in.LossWarn != nil {
		t.LossWarn = *in.LossWarn
	}
	if in.LossCrit != nil {
		t.LossCrit = *in.LossCrit
	}
	if in.LatFactor != nil {
		t.LatFactor = *in.LatFactor
	}
	if in.CertOff != nil {
		t.CertOff = *in.CertOff
	}
	if in.KeepDays != nil {
		if *in.KeepDays < 0 || *in.KeepDays > 3650 {
			writeErr(w, 400, "keep_days must be between 0 (instance default) and 3650")
			return
		}
		t.KeepDays = *in.KeepDays
	}
	if in.HideHost != nil {
		t.HideHost = *in.HideHost
	}
	if in.TraceHours != nil {
		if *in.TraceHours < 0 || *in.TraceHours > 720 {
			writeErr(w, 400, "trace_hours must be between 0 (instance default) and 720")
			return
		}
		t.TraceHours = *in.TraceHours
	}
	if in.Public != nil {
		t.Public = *in.Public
	}
	if in.Enabled != nil {
		t.Enabled = *in.Enabled
	}
	if err := a.store.UpdateTarget(t); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	go ovCache.build()
	writeJSON(w, t)
}

// targetsCheck asks the probe to measure a target right away.
func (a *API) targetsCheck(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	if _, err := a.store.TargetByID(id); err != nil {
		writeErr(w, 404, "target not found")
		return
	}
	checkRequests.Push(id)
	writeJSON(w, map[string]any{"queued": true})
}

func (a *API) categoriesPatch(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	var in struct {
		MenuFR, MenuEN *string
		Public         *bool
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := a.store.UpdateCategory(id, in.MenuFR, in.MenuEN, in.Public); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	go ovCache.build()
	writeJSON(w, map[string]any{"ok": true})
}

// categoryParamsGet answers with the category's parameters and, per field,
// how many of its targets take their value from it.
func (a *API) categoryParamsGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	writeJSON(w, map[string]any{
		"params":     a.store.CategoryParams()[id],
		"inheriting": a.store.InheritCounts(id),
	})
}

func writeCategoryError(w http.ResponseWriter, err error) {
	var input categoryInputError
	if errors.As(err, &input) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	log.Printf("category update failed: %v", err)
	writeErr(w, http.StatusInternalServerError, "could not save category settings")
}

// categoryParamsPut stores what a category lends to its targets. Dynamic
// binding: the values are not copied anywhere, so changing them changes what
// every inheriting target measures, at once. The answer says how many that
// is, because an edit should state its own reach.
func (a *API) categoryParamsPut(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	var p TargetParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := a.store.SetCategoryParams(id, p); err != nil {
		writeCategoryError(w, err)
		return
	}
	go ovCache.build()
	writeJSON(w, map[string]any{"ok": true, "inheriting": a.store.InheritCounts(id)})
}

// categoryReset puts targets of a category back to inheriting: the named
// fields are cleared on every target of the category, so the category's
// value applies. Without it, a category parameter would change nothing on
// an instance whose targets all carry explicit values — which is every
// instance upgrading to this version.
func (a *API) categoryReset(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	var in struct {
		Fields []string `json:"fields"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	n, err := a.store.ResetToInherit(id, in.Fields)
	if err != nil {
		writeCategoryError(w, err)
		return
	}
	go ovCache.build()
	writeJSON(w, map[string]any{"targets": n})
}

func (a *API) categoriesDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	if err := a.store.DeleteCategory(id); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	go ovCache.build()
	w.WriteHeader(http.StatusNoContent)
}

// alertsGet returns the local alerting settings and the recent incidents.
func (a *API) alertsGet(w http.ResponseWriter, r *http.Request, u *User) {
	out := map[string]any{"config": a.store.AlertConfig()}
	if a.alerter != nil {
		if inc, err := a.alerter.Incidents(30); err == nil {
			out["incidents"] = inc
		}
	}
	n := loadNotifyConfig(a.store)
	out["smtp_ready"] = n.SMTPHost != "" && n.From != ""
	writeJSON(w, out)
}

func (a *API) alertsPut(w http.ResponseWriter, r *http.Request, u *User) {
	var c AlertConfig
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if c.AfterMinutes < 1 || c.AfterMinutes > 1440 {
		writeErr(w, 400, "after_minutes must be between 1 and 1440")
		return
	}
	if c.RepeatHours < 1 || c.RepeatHours > 168 {
		writeErr(w, 400, "repeat_hours must be between 1 and 168")
		return
	}
	if c.Enabled && strings.TrimSpace(c.Recipients) == "" && strings.TrimSpace(c.WebhookURL) == "" {
		writeErr(w, 400, "give at least one recipient address or a webhook")
		return
	}
	for _, addr := range splitList(c.Recipients) {
		if _, err := mail.ParseAddress(addr); err != nil {
			writeErr(w, 400, fmt.Sprintf("%q is not a valid email address", addr))
			return
		}
	}
	if err := a.store.SetAlertConfig(c); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	a.store.Audit(u, clientIP(r), "alerts_settings", "alerts", "")
	writeJSON(w, map[string]any{"ok": true})
}

// channelsGet returns the configured channels, with secrets blanked: they
// are stored, never shown again.
func (a *API) channelsGet(w http.ResponseWriter, r *http.Request, u *User) {
	set := a.store.Channels()
	for i := range set.Channels {
		c := &set.Channels[i]
		for _, secret := range []*string{&c.Pass, &c.AuthToken, &c.AppSecret, &c.Token} {
			if *secret != "" {
				*secret = "********"
			}
		}
	}
	writeJSON(w, set)
}

func (a *API) channelsPut(w http.ResponseWriter, r *http.Request, u *User) {
	var in ChannelSet
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	old := map[string]Channel{}
	for _, c := range a.store.Channels().Channels {
		old[c.ID] = c
	}
	for i := range in.Channels {
		c := &in.Channels[i]
		if c.ID == "" {
			c.ID = fmt.Sprintf("%d-%d", time.Now().Unix(), i)
		}
		// A blanked secret means "keep the stored one".
		if prev, ok := old[c.ID]; ok {
			keep := func(v *string, was string) {
				if *v == "********" {
					*v = was
				}
			}
			keep(&c.Pass, prev.Pass)
			keep(&c.AuthToken, prev.AuthToken)
			keep(&c.AppSecret, prev.AppSecret)
			keep(&c.Token, prev.Token)
		}
		if err := checkChannel(c); err != nil {
			writeErr(w, 400, fmt.Sprintf("%s: %v", c.Name, err))
			return
		}
	}
	if err := a.store.SetChannels(in); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	alertChannels = in
	a.store.Audit(u, clientIP(r), "channels_settings", "channels", "")
	writeJSON(w, map[string]any{"ok": true})
}

// channelsTest sends a real message through one channel and reports what
// the provider answered: a channel that is never tested is a channel that
// fails the night it matters.
func (a *API) channelsTest(w http.ResponseWriter, r *http.Request, u *User) {
	var in struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	site := a.store.Site()
	for _, c := range a.store.Channels().Channels {
		if c.ID != in.ID {
			continue
		}
		subject := "[smokestack] Test message"
		body := fmt.Sprintf("This is a test sent from the back-office of %s by %s.\n\n"+
			"If you are reading it, alerts will reach you through %q.\n",
			site.Title, u.Email, c.Name)
		if err := c.Send(subject, body); err != nil {
			writeErr(w, 502, err.Error())
			return
		}
		a.store.Audit(u, clientIP(r), "channel_test", "channel", c.Name)
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	writeErr(w, 404, "channel not found")
}

// targetsArchived lists the archived targets: their measurements are still
// there, and each can be purged for good.
func (a *API) targetsArchived(w http.ResponseWriter, r *http.Request) {
	list, err := a.store.ArchivedTargets()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, list)
}

// categoriesMove changes the order categories appear in on the public page.
func (a *API) categoriesMove(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "invalid identifier")
		return
	}
	if err := a.store.MoveCategory(id, r.URL.Query().Get("dir") != "down"); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	go ovCache.build()
	writeJSON(w, map[string]any{"ok": true})
}
