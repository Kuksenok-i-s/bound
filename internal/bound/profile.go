package bound

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// logProfile summarises the arrival process of timestamped log lines: rate per
// bin, duplicate collapse, inter-arrival spread, over-dispersion and an
// exponential-kernel Hawkes fit. Output is a bounded set of lines; the raw
// timestamps never leave the process.
type logProfile struct {
	ts         []float64 // seconds since first
	frac       []float64 // fractional seconds of each stamp (for resolution)
	t0         time.Time
	untimed    int
	stamped    bool
	resolution float64 // detected quantisation in seconds; 0 = unknown/fine
}

func (p *logProfile) add(t time.Time, ok bool) {
	if !ok {
		p.untimed++
		return
	}
	if len(p.ts) == 0 {
		p.t0 = t
	}
	p.ts = append(p.ts, t.Sub(p.t0).Seconds())
	p.frac = append(p.frac, float64(t.Nanosecond())/1e9)
}

var niceBins = []time.Duration{
	time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second,
	time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

func autoBin(span float64, maxBins int) time.Duration {
	for _, b := range niceBins {
		if span/b.Seconds() <= float64(maxBins) {
			return b
		}
	}
	return niceBins[len(niceBins)-1]
}

func (p *logProfile) detectResolution() float64 {
	if len(p.frac) == 0 {
		return 0
	}
	zero := 0
	for _, f := range p.frac {
		if f == 0 {
			zero++
		}
	}
	if float64(zero) >= 0.99*float64(len(p.frac)) {
		return 1.0 // 1s stamps
	}
	return 0
}

func (p *logProfile) render(e *envelope, l Limits, bin, gap time.Duration) {
	e.section("profile")
	e.line("about: arrival-time statistics of the selected lines, not their content; heuristic, parameters shown so the verdict can be checked; use it to pick the next --since/--grep, not as a root cause")
	if p.stamped {
		e.line("about: times are when bound received each line (--stamp), not when the program wrote it; block-buffered stdout arrives in bursts and a replayed log arrives all at once, so prefer the tool's own timestamps when it has them")
	}
	if len(p.ts) == 0 {
		e.linef("events=0 untimed=%d; no leading timestamp recognised, profile unavailable", p.untimed)
		return
	}
	sort.Float64s(p.ts)
	if first := p.ts[0]; first != 0 {
		p.t0 = p.t0.Add(time.Duration(first * float64(time.Second)))
		for i := range p.ts {
			p.ts[i] -= first
		}
	}
	span := p.ts[len(p.ts)-1]
	if span <= 0 {
		span = 1e-3
	}
	p.resolution = p.detectResolution()
	if bin <= 0 {
		bin = autoBin(span, l.ProfileBins)
	}
	raw := len(p.ts)
	e.linef("events=%d untimed=%d span=%s rate=%s", raw, p.untimed, shortDur(span), ratePerSec(float64(raw)/span))
	if p.resolution > 0 {
		e.linef("resolution=%s (timestamps appear quantised; periodicity below 3×resolution is ignored)", shortDur(p.resolution))
	}

	counts := histogram(p.ts, span, bin.Seconds())
	binFano := fano(counts)
	e.linef("bins=%d width=%s shown=%d fano=%.1f (poisson=1; >1 clustered, <1 regular)", len(counts), shortDur(bin.Seconds()), min(len(counts), l.ProfileBins), binFano)
	p.renderBins(e, counts, bin, l.ProfileBins)

	ev, linesPer := collapseChain(p.ts, gap.Seconds())
	if len(ev) < 3 {
		e.linef("collapsed gap=%s logical_events=%d; too few events for inter-arrival or fit", gap, len(ev))
		return
	}
	gaps := make([]float64, len(ev)-1)
	for i := 1; i < len(ev); i++ {
		gaps[i-1] = ev[i] - ev[i-1]
	}
	sort.Float64s(gaps)
	p10, p50, p90 := quantile(gaps, 0.1), quantile(gaps, 0.5), quantile(gaps, 0.9)
	e.linef("collapsed gap=%s logical_events=%d (%.1f lines/event) interarrival p10=%s p50=%s p90=%s", gap, len(ev), linesPer, shortDur(p10), shortDur(p50), shortDur(p90))
	// Collapse that manufactures a period near --gap is not a real timer.
	if float64(len(ev)) < 0.30*float64(raw) && p50 <= 1.5*gap.Seconds() {
		e.line("verdict: inconclusive (collapse absorbed most lines into gap-spaced events; lower --gap)")
		return
	}

	minPeriod := 3 * math.Max(gap.Seconds(), p.resolution)
	cv := 0.0
	if p50 > 0 {
		mean, std := meanStd(gaps)
		if mean > 0 {
			cv = std / mean
		}
	}
	regular := len(ev) >= 10 && p10 > 0 && cv < 0.15 && p50 > minPeriod
	if !regular {
		// Rayleigh peak search for a timer mixed with noise
		if period, ok := findPeriodicPeak(gaps, minPeriod); ok {
			e.linef("periodicity_peak=%s (Rayleigh-style inter-arrival mode)", shortDur(period))
			regular = true
			p50 = period
		}
	}

	if len(ev) < 20 {
		e.line("hawkes: skipped (needs ≥20 logical events)")
		if regular {
			e.line("verdict: " + periodicVerdict(p50, binFano))
		} else {
			e.line("verdict: too few events for a clustering test")
		}
		return
	}
	fitEv := ev
	if len(fitEv) > l.ProfileFit {
		fitEv = fitEv[len(fitEv)-l.ProfileFit:]
	}
	base := fitEv[0]
	rel := make([]float64, len(fitEv))
	for i, t := range fitEv {
		rel[i] = t - base
	}
	T := rel[len(rel)-1] + 1e-3
	minDecay := math.Max(gap.Seconds(), p.resolution)
	if minDecay <= 0 {
		minDecay = 1e-3
	}
	h := fitHawkesConstrained(rel, T, minDecay, T/20)
	llP := poissonLogLik(len(rel), T)
	gain := h.logLik - llP
	e.linef("hawkes fit_events=%d mu=%s branching=%.2f decay=%s poisson_mu=%s dlogL=%.0f", len(rel), ratePerSec(h.mu), h.branching(), shortDur(h.decay()), ratePerSec(float64(len(rel))/T), gain)

	// Stationarity: coarse-block dispersion vs Hawkes prediction 1/(1-n)^2
	blockFano := coarseFano(rel, 10)
	pred := 1.0
	if n := h.branching(); n < 0.99 {
		pred = 1 / ((1 - n) * (1 - n))
	}
	nonstat := blockFano > 3*pred || h.decay() > T/20

	e.line("verdict: " + verdict(h, gain, gap.Seconds(), regular, p50, binFano, nonstat))
}

func meanStd(xs []float64) (mean, std float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	for _, x := range xs {
		mean += x
	}
	mean /= float64(len(xs))
	for _, x := range xs {
		d := x - mean
		std += d * d
	}
	if len(xs) > 1 {
		std = math.Sqrt(std / float64(len(xs)-1))
	}
	return mean, std
}

func coarseFano(ts []float64, blocks int) float64 {
	if len(ts) < blocks || blocks < 2 {
		return math.NaN()
	}
	T := ts[len(ts)-1]
	if T <= 0 {
		return math.NaN()
	}
	w := T / float64(blocks)
	counts := make([]int, blocks)
	for _, t := range ts {
		i := int(t / w)
		if i >= blocks {
			i = blocks - 1
		}
		counts[i]++
	}
	return fano(counts)
}

func findPeriodicPeak(sortedGaps []float64, minPeriod float64) (float64, bool) {
	if len(sortedGaps) < 20 {
		return 0, false
	}
	// histogram of gaps into ~40 bins over [minPeriod, p90*1.5]
	hi := sortedGaps[len(sortedGaps)*9/10] * 1.5
	if hi <= minPeriod {
		return 0, false
	}
	nb := 40
	width := (hi - minPeriod) / float64(nb)
	if width <= 0 {
		return 0, false
	}
	counts := make([]int, nb)
	for _, g := range sortedGaps {
		if g < minPeriod || g > hi {
			continue
		}
		i := int((g - minPeriod) / width)
		if i >= nb {
			i = nb - 1
		}
		counts[i]++
	}
	type peak struct{ i, n int }
	var peaks []peak
	for i, n := range counts {
		if i > 0 && i < nb-1 && n >= counts[i-1] && n >= counts[i+1] && n > 0 {
			peaks = append(peaks, peak{i, n})
		}
	}
	sort.Slice(peaks, func(a, b int) bool { return peaks[a].n > peaks[b].n })
	if len(peaks) == 0 || peaks[0].n < len(sortedGaps)/10 {
		return 0, false
	}
	period := minPeriod + (float64(peaks[0].i)+0.5)*width
	return period, true
}

func periodicVerdict(period, binFano float64) string {
	s := fmt.Sprintf("periodic (period≈%s); a timer or fixed retry, not a random arrival process", shortDur(period))
	if binFano > 10 {
		s += "; activity itself comes in windows (bin fano≫1), see the histogram"
	}
	return s
}

func (p *logProfile) renderBins(e *envelope, counts []int, bin time.Duration, maxShown int) {
	type cell struct {
		idx, n int
	}
	cells := make([]cell, len(counts))
	peak := 0
	for i, c := range counts {
		cells[i] = cell{i, c}
		peak = max(peak, c)
	}
	if len(cells) > maxShown {
		sort.Slice(cells, func(a, b int) bool { return cells[a].n > cells[b].n })
		cells = cells[:maxShown]
		sort.Slice(cells, func(a, b int) bool { return cells[a].idx < cells[b].idx })
		e.linef("showing the %d largest bins; the full histogram needs a wider --bin", maxShown)
	}
	layout := "15:04:05"
	switch {
	case bin >= 24*time.Hour:
		layout = "01-02"
	case bin >= time.Minute:
		layout = "15:04"
	}
	width := 1
	for n := peak; n >= 10; n /= 10 {
		width++
	}
	for _, c := range cells {
		at := p.t0.Add(time.Duration(c.idx) * bin).Format(layout)
		bar := ""
		if c.n > 0 {
			bar = strings.Repeat("#", max(1, 30*c.n/peak))
		}
		e.linef("  %s %*d %s", at, width, c.n, bar)
	}
}

func histogram(ts []float64, span, bin float64) []int {
	nb := max(1, int(span/bin)+1)
	counts := make([]int, nb)
	for _, t := range ts {
		counts[min(nb-1, int(t/bin))]++
	}
	return counts
}

func fano(counts []int) float64 {
	if len(counts) < 2 {
		return math.NaN()
	}
	sum := 0.0
	for _, c := range counts {
		sum += float64(c)
	}
	mean := sum / float64(len(counts))
	if mean == 0 {
		return math.NaN()
	}
	v := 0.0
	for _, c := range counts {
		d := float64(c) - mean
		v += d * d
	}
	return v / float64(len(counts)-1) / mean
}

// collapseChain merges timestamps closer than gap into one logical event,
// chaining from the previous line (not the event start).
func collapseChain(ts []float64, gap float64) (events []float64, linesPerEvent float64) {
	if len(ts) == 0 {
		return nil, 0
	}
	events = []float64{ts[0]}
	prev := ts[0]
	n := 1
	for _, t := range ts[1:] {
		if t-prev >= gap {
			events = append(events, t)
		}
		prev = t
		n++
	}
	return events, float64(n) / float64(len(events))
}

func collapse(ts []float64, gap float64) []float64 {
	ev, _ := collapseChain(ts, gap)
	return ev
}

func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(q * float64(len(sorted)-1))
	return sorted[i]
}

type hawkes struct {
	mu, alpha, beta float64
	logLik          float64
}

func (h hawkes) branching() float64 {
	if h.beta == 0 {
		return 0
	}
	return h.alpha / h.beta
}
func (h hawkes) decay() float64 {
	if h.beta == 0 {
		return 0
	}
	return 1 / h.beta
}

func poissonLogLik(n int, T float64) float64 {
	mu := float64(n) / T
	return float64(n)*math.Log(mu) - mu*T
}

func hawkesLogLik(ts []float64, T, mu, alpha, beta float64) float64 {
	ll, A := 0.0, 0.0
	for i, t := range ts {
		if i > 0 {
			A = math.Exp(-beta*(t-ts[i-1])) * (1 + A)
		}
		lam := mu + alpha*A
		if lam <= 0 {
			return math.Inf(-1)
		}
		ll += math.Log(lam)
	}
	comp := mu * T
	for _, t := range ts {
		comp += alpha / beta * (1 - math.Exp(-beta*(T-t)))
	}
	return ll - comp
}

func fitHawkes(ts []float64, T float64) hawkes {
	return fitHawkesConstrained(ts, T, 1e-3, T)
}

func fitHawkesConstrained(ts []float64, T, minDecay, maxDecay float64) hawkes {
	n := float64(len(ts))
	if maxDecay <= minDecay {
		maxDecay = minDecay * 10
	}
	neg := func(x []float64) float64 {
		// x[0]=log mu, x[1]=logit branching in (0,0.999), x[2]=log decay in [min,max]
		mu := math.Exp(x[0])
		br := 0.999 / (1 + math.Exp(-x[1]))
		decay := minDecay + (maxDecay-minDecay)/(1+math.Exp(-x[2]))
		beta := 1 / decay
		alpha := br * beta
		return -hawkesLogLik(ts, T, mu, alpha, beta)
	}
	best, bestV := []float64(nil), math.Inf(1)
	for _, decay0 := range []float64{minDecay * 2, (minDecay + maxDecay) / 2, maxDecay / 2} {
		if decay0 <= 0 {
			continue
		}
		// invert transforms for start
		br0 := 0.5
		x0 := []float64{
			math.Log(0.5 * n / T),
			math.Log(br0 / (0.999 - br0)),
			math.Log((decay0 - minDecay) / (maxDecay - decay0 + 1e-12)),
		}
		x, v := nelderMead(neg, x0, 0.5, 300)
		if v < bestV {
			best, bestV = x, v
		}
	}
	mu := math.Exp(best[0])
	br := 0.999 / (1 + math.Exp(-best[1]))
	decay := minDecay + (maxDecay-minDecay)/(1+math.Exp(-best[2]))
	beta := 1 / decay
	return hawkes{mu: mu, alpha: br * beta, beta: beta, logLik: -bestV}
}

func nelderMead(f func([]float64) float64, x0 []float64, step float64, iters int) ([]float64, float64) {
	n := len(x0)
	pts := make([][]float64, n+1)
	vals := make([]float64, n+1)
	for i := range pts {
		p := append([]float64(nil), x0...)
		if i > 0 {
			p[i-1] += step
		}
		pts[i], vals[i] = p, f(p)
	}
	idx := make([]int, n+1)
	for it := 0; it < iters; it++ {
		for i := range idx {
			idx[i] = i
		}
		sort.Slice(idx, func(a, b int) bool { return vals[idx[a]] < vals[idx[b]] })
		sp, sv := make([][]float64, n+1), make([]float64, n+1)
		for i, j := range idx {
			sp[i], sv[i] = pts[j], vals[j]
		}
		pts, vals = sp, sv
		if math.Abs(vals[n]-vals[0]) < 1e-7 {
			break
		}
		cen := make([]float64, n)
		for _, p := range pts[:n] {
			for j := range cen {
				cen[j] += p[j] / float64(n)
			}
		}
		move := func(k float64) []float64 {
			q := make([]float64, n)
			for j := range q {
				q[j] = cen[j] + k*(pts[n][j]-cen[j])
			}
			return q
		}
		refl := move(-1)
		fr := f(refl)
		switch {
		case fr < vals[0]:
			exp := move(-2)
			if fe := f(exp); fe < fr {
				pts[n], vals[n] = exp, fe
			} else {
				pts[n], vals[n] = refl, fr
			}
		case fr < vals[n-1]:
			pts[n], vals[n] = refl, fr
		default:
			con := move(0.5)
			if fc := f(con); fc < vals[n] {
				pts[n], vals[n] = con, fc
				continue
			}
			for i := 1; i <= n; i++ {
				for j := range pts[i] {
					pts[i][j] = pts[0][j] + 0.5*(pts[i][j]-pts[0][j])
				}
				vals[i] = f(pts[i])
			}
		}
	}
	bi := 0
	for i := range vals {
		if vals[i] < vals[bi] {
			bi = i
		}
	}
	return pts[bi], vals[bi]
}

// Significance gate: 2*gain ~ chi-square(2); 13.8 ≈ p=0.001.
const hawkesGainGate = 13.8

func verdict(h hawkes, gain, gap float64, regular bool, period, binFano float64, nonstat bool) string {
	n := h.branching()
	switch {
	case regular:
		return periodicVerdict(period, binFano)
	case 2*gain < hawkesGainGate:
		return "poisson-like: no significant clustering"
	case nonstat:
		return "clustered: changing load and self-excitation are not distinguishable from arrival times; read the bins"
	case n > 0.2 && h.decay() < 2*gap:
		return fmt.Sprintf("excitation decays within %s (<2×gap): multi-line events, not a cascade; raise --gap", shortDur(h.decay()))
	case n >= 0.95:
		return "clustered: changing load and self-excitation are not distinguishable from arrival times; read the bins"
	case n >= 0.15:
		return fmt.Sprintf("self-exciting cascade: ~%.0f%% of events consistent with a prior event within ~%s", 100*n, shortDur(h.decay()))
	default:
		return "poisson-like: no significant self-excitation; a rate threshold per bin is sufficient"
	}
}

func shortDur(sec float64) string {
	switch {
	case sec < 1e-3:
		return fmt.Sprintf("%.0fµs", sec*1e6)
	case sec < 1:
		return fmt.Sprintf("%.0fms", sec*1e3)
	case sec < 60:
		return fmt.Sprintf("%.2fs", sec)
	case sec < 3600:
		return fmt.Sprintf("%.1fm", sec/60)
	}
	return fmt.Sprintf("%.1fh", sec/3600)
}

func ratePerSec(r float64) string {
	switch {
	case r >= 1:
		return fmt.Sprintf("%.2f/s", r)
	case r*60 >= 1:
		return fmt.Sprintf("%.2f/min", r*60)
	}
	return fmt.Sprintf("%.2f/h", r*3600)
}

func parseDurationFlag(flags map[string]string, key string, def time.Duration) (time.Duration, error) {
	v, ok := flags[key]
	if !ok {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("bad --%s %q (use 60s, 5m, 100ms)", key, v)
	}
	return d, nil
}
