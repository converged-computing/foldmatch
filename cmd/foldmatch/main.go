// foldmatch matches jobspecs against a folded resource graph.
//
//	foldmatch bench -graph exact.json -jobs jobs.txt -phase stream -mode reserve -out run.json
//
// jobs.txt lists one jobspec file (JSON) per line, in submission order. In the
// single phase each job is matched and cancelled, so each sees an empty graph;
// in the stream phase allocations are kept. Every job is submitted at time 0,
// as in Fluxion's resource-query.
//
// The time recorded for a job covers what Fluxion's own per-match timer
// covers: parsing the jobspec, matching, and writing the resource set.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"time"

	"github.com/converged-computing/foldmatch/pkg/fold"
)

type result struct {
	Job     string `json:"job"`
	Verdict string `json:"verdict"` // allocated, reserved, busy, unsatisfiable
	At      int64  `json:"at"`
	Nanos   int64  `json:"ns"`
	Bytes   int    `json:"resource_set_bytes"`
}

type report struct {
	Graph         string   `json:"graph"`
	Phase         string   `json:"phase"`
	Mode          string   `json:"mode"`
	Policy        string   `json:"policy"`
	Vertices      int      `json:"vertices"`
	DistinctNodes int      `json:"distinct_nodes"`
	LoadSeconds   float64  `json:"load_seconds"`
	HeapMB        float64  `json:"heap_mb"`
	NodesAfter    int      `json:"distinct_nodes_after"`
	NodesPeak     int      `json:"distinct_nodes_peak"`
	Sweeps        int      `json:"sweeps"`
	MaxSegments   int      `json:"max_timeline_moments"`
	UnitEvals     int64    `json:"unit_evals"`
	UnitHits      int64    `json:"unit_hits"`
	AllocEvals    int64    `json:"alloc_evals"`
	AllocHits     int64    `json:"alloc_hits"`
	Rounds        int      `json:"rounds"`
	Results       []result `json:"results"`
}

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 || os.Args[1] != "bench" {
		log.Fatal("usage: foldmatch bench -graph exact.json -jobs jobs.txt [flags]")
	}
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	graphPath := fs.String("graph", "", "exact resource graph, JSON Graph Format")
	jobsPath := fs.String("jobs", "", "file listing jobspec files (JSON), one per line")
	phase := fs.String("phase", "single", "single: match and cancel each job; stream: keep allocations")
	mode := fs.String("mode", "allocate", "allocate: now or not at all; reserve: now, or else the earliest later start")
	policy := fs.String("policy", "first", "first (lowest children first) or high (highest first)")
	nodex := fs.Bool("node-exclusive", false, "a job holds every node it touches exclusively")
	growth := fs.Float64("sweep", 4, "clean up stored states when the store has grown this many times; 0 keeps everything")
	timeless := fs.Bool("timeless", false, "ignore run times: every job holds its resources until cancelled, so there is no schedule to keep")
	hosts := fs.Bool("hosts", false, "keep node names and ranks so constraints can name them; nodes then do not fold")
	subsystem := fs.String("subsystem", "", "the hierarchy to match in, when the graph file holds several (default containment)")
	viewNames := fs.String("views", "", "hierarchies requests may be written against, comma-separated (a jobspec names one in "+
		"attributes.system.subsystem; the first is the default). A job placed in one is held in all")
	var extra []string
	fs.Func("with", "one more subsystem from its own graph file, as name=file; may be given more than once", func(v string) error {
		if !strings.Contains(v, "=") {
			return fmt.Errorf("want name=file")
		}
		extra = append(extra, v)
		return nil
	})
	whyNot := fs.Bool("satisfiability", true, "allocate mode: when a job cannot start, also work out whether it ever could")
	names := fs.Bool("names", true, "keep vertex names and write each resource set as paths")
	rounds := fs.Int("rounds", 1, "repeat the phase from an empty graph and keep each job's fastest time; "+
		"the memo tables stay, so rounds after the first measure the warm matcher")
	setsPath := fs.String("sets", "", "write every job's resource set here, one JSON object per line (first round)")
	out := fs.String("out", "", "write the report here (default stdout)")
	profile := fs.String("cpuprofile", "", "write a CPU profile of the matching loop here")
	fs.Parse(os.Args[2:])
	if *policy != "first" && *policy != "high" {
		log.Fatalf("unknown policy %q", *policy)
	}

	t0 := time.Now()
	var g *fold.Graph
	var views *fold.Views
	var vertices int
	var err error
	if *viewNames != "" {
		if views, err = fold.LoadViews(*graphPath, fold.Options{Hosts: *hosts}, strings.Split(*viewNames, ",")); err != nil {
			log.Fatalf("graph: %v", err)
		}
		g, vertices = views.View(views.Names()[0]), views.Vertex
	} else if g, vertices, err = fold.LoadJGFWith(*graphPath, fold.Options{Hosts: *hosts, Subsystem: *subsystem}); err != nil {
		log.Fatalf("graph: %v", err)
	}
	graphs := []*fold.Graph{g}
	if views != nil {
		graphs = graphs[:0]
		for _, name := range views.Names() {
			graphs = append(graphs, views.View(name))
		}
	}
	for _, v := range extra {
		name, file, _ := strings.Cut(v, "=")
		for _, one := range graphs {
			if err := one.AddSubsystem(name, file); err != nil {
				log.Fatalf("subsystem %s: %v", name, err)
			}
		}
	}
	for _, one := range graphs {
		one.S.High = *policy == "high"
		one.NodeExclusive = *nodex
		one.SweepGrowth = *growth
	}
	// With views a job is placed in the one its jobspec names and held in all.
	parse := func(blob []byte) (*fold.Graph, *fold.Request, error) {
		if views != nil {
			return views.Parse(blob)
		}
		req, err := g.ParseJobspec(blob)
		return g, req, err
	}
	allocate := func(id int64, in *fold.Graph, req *fold.Request) bool {
		if views != nil {
			return views.Allocate(id, in, req, 0)
		}
		return in.Allocate(id, req, 0)
	}
	reserve := func(id int64, in *fold.Graph, req *fold.Request) (int64, bool) {
		if views != nil {
			return views.AllocateOrReserve(id, in, req, 0)
		}
		return in.AllocateOrReserve(id, req, 0)
	}
	resources := func(id int64, out *bytes.Buffer) {
		if views != nil {
			views.Resources(id, out)
			return
		}
		g.Resources(id, out)
	}
	cancel := func(id int64) {
		if views != nil {
			views.Cancel(id)
			return
		}
		g.Cancel(id)
	}
	rep := report{Graph: *graphPath, Phase: *phase, Mode: *mode, Policy: *policy, Vertices: vertices,
		DistinctNodes: g.S.Nodes(), LoadSeconds: time.Since(t0).Seconds(), Rounds: *rounds}
	heap := func() float64 {
		runtime.GC()
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		return float64(mem.HeapAlloc) / (1 << 20)
	}
	if !*names {
		for _, one := range graphs {
			one.Names = nil
		}
	}
	rep.HeapMB = heap()

	type job struct {
		name string
		blob []byte
	}
	var jobs []job
	list, err := os.Open(*jobsPath)
	if err != nil {
		log.Fatalf("jobs: %v", err)
	}
	scan := bufio.NewScanner(list)
	for scan.Scan() {
		path := strings.TrimSpace(scan.Text())
		if path == "" {
			continue
		}
		blob, err := os.ReadFile(path)
		if err != nil {
			log.Fatalf("jobspec: %v", err)
		}
		jobs = append(jobs, job{strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), blob})
	}
	list.Close()

	if *profile != "" {
		file, err := os.Create(*profile)
		if err != nil {
			log.Fatal(err)
		}
		pprof.StartCPUProfile(file)
		defer pprof.StopCPUProfile()
	}
	rep.Results = make([]result, len(jobs))
	var set bytes.Buffer
	var sets *bufio.Writer
	if *setsPath != "" {
		file, err := os.Create(*setsPath)
		if err != nil {
			log.Fatal(err)
		}
		defer file.Close()
		sets = bufio.NewWriter(file)
		defer sets.Flush()
	}
	for round := 0; round < *rounds; round++ {
		for i, j := range jobs {
			id := int64(i)
			set.Reset()
			start := time.Now()
			in, req, err := parse(j.blob)
			if err != nil {
				log.Fatalf("%s: %v", j.name, err)
			}
			if *timeless {
				req.Duration = 0
			}
			verdict, at := "allocated", int64(0)
			if *mode == "reserve" {
				when, ok := reserve(id, in, req)
				switch {
				case !ok:
					verdict = "unsatisfiable"
				case when > 0:
					verdict, at = "reserved", when
				}
			} else if !allocate(id, in, req) {
				verdict = "busy"
				if *whyNot && !in.Satisfiable(req) {
					verdict = "unsatisfiable"
				}
			}
			resources(id, &set)
			ns := time.Since(start).Nanoseconds()
			r := &rep.Results[i]
			if round == 0 || ns < r.Nanos {
				r.Nanos = ns
			}
			if round > 0 && (r.Verdict != verdict || r.At != at) {
				log.Fatalf("%s: answer changed between rounds: %s at %d, then %s at %d", j.name, r.Verdict, r.At, verdict, at)
			}
			r.Job, r.Verdict, r.At, r.Bytes = j.name, verdict, at, set.Len()
			if sets != nil && round == 0 {
				line, _ := json.Marshal(map[string]any{"job": j.name, "verdict": verdict, "at": at,
					"resources": strings.Fields(set.String())})
				sets.Write(append(line, '\n'))
			}
			if *phase == "single" {
				cancel(id)
			}
			rep.MaxSegments = max(rep.MaxSegments, g.Segments())
		}
		if views != nil { // every view must hold the same jobs at every moment
			if err := views.Check(); err != nil {
				log.Fatalf("the views disagree: %v", err)
			}
		}
		for i := range jobs {
			cancel(int64(i))
		}
		if empty := g.Empty(); !empty || (views != nil && !views.Empty()) {
			log.Fatal("graph did not return to its empty state after every job was cancelled")
		}
	}
	rep.NodesAfter, rep.NodesPeak, rep.Sweeps = g.S.Nodes(), g.S.Peak, g.S.Sweeps
	rep.UnitEvals, rep.UnitHits = g.S.UnitEvals, g.S.UnitHits
	rep.AllocEvals, rep.AllocHits = g.S.AllocEvals, g.S.AllocHits

	blob, _ := json.MarshalIndent(rep, "", " ")
	if *out == "" {
		fmt.Println(string(blob))
		return
	}
	if err := os.WriteFile(*out, blob, 0o644); err != nil {
		log.Fatal(err)
	}
}
