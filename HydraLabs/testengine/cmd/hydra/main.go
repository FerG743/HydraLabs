// hydra: the Jira -> test pipeline's brain. Polls (or is handed) issues, routes each to the cheapest tier
// that can finish it, and keeps a run record with the tokens spent.
//
//	hydra poll --out out --app Portal --portal-url http://host:3000 [--comment]
//	hydra crawl --profile profiles/app.json --watch :8099 --headed   (read-only; watch it at http://localhost:8099)
//	hydra run  --key DWQ-130 --intent automate --html fixtures/DWQ-130.html --summary "TC-1 - ..."
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

// engineDir: where the code is (tools/, templates/, agent/). The working directory when it is the engine, otherwise
// the folder above the binary (testengine/bin/hydra, also through a symlink), so hydra works from any folder.
func engineDir() string {
	isEngine := func(d string) bool { return fileExists(filepath.Join(d, "tools", "crawl", "crawl.py")) }
	here, _ := os.Getwd()
	for d := here; ; d = filepath.Dir(d) { // run from a subfolder (testengine/cmd/hydra): the engine is an ancestor
		if isEngine(d) {
			return d
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			if dir := filepath.Dir(filepath.Dir(exe)); isEngine(dir) {
				return dir
			}
		}
	}
	return here
}

// defaultRegistry: this installation's projects.json, outside the engine's repo so a team's setup (projects, profiles,
// login steps) is never committed with the code. $HYDRA_HOME, else ~/.hydra; an engine folder that still holds its
// own projects.json (an install from before ~/.hydra) keeps using it until it is moved.
func defaultRegistry() string {
	if h := os.Getenv("HYDRA_HOME"); h != "" {
		return filepath.Join(expand(h), "projects.json")
	}
	home, legacy := expand("~/.hydra/projects.json"), filepath.Join(engineDir(), "projects.json")
	if !fileExists(home) && fileExists(legacy) {
		return legacy
	}
	return home
}

// cfgFlags: defaults, then the --profile file, then explicit flags. A new web app is a new profile file, not new code.
func cfgFlags(fs *flag.FlagSet, args []string) (*Config, error) {
	here := engineDir()
	defOut, defAppMap := filepath.Join(here, "out", "hydra"), filepath.Join(here, "tools", "jira", "appmap")
	c := &Config{Out: defOut, ToolsDir: filepath.Join(here, "tools", "jira"),
		AppMap: defAppMap, Python: "python3", Lang: "en", MaxTurns: 25,
		LMURL: "http://127.0.0.1:1234/v1", MaxPages: 25, BaseBranch: "main", StabilityRuns: 3, Crawler: filepath.Join(here, "tools", "crawl", "crawl.py"), Knowledge: filepath.Join(here, "knowledge"), JQL: `labels in ("automate", "execute") ORDER BY key ASC`} // "execute" is a reserved JQL word: it must be quoted
	profilePath, project := argValue(args, "profile"), argValue(args, "project")
	regPath := argValue(args, "registry")
	if regPath == "" && fileExists(defaultRegistry()) {
		regPath = defaultRegistry()
	}
	if regPath != "" && (project != "" || profilePath == "") {
		reg, err := LoadRegistry(regPath)
		if err != nil {
			return nil, err
		}
		c.Registry = reg
	}
	if project != "" {
		if c.Registry == nil {
			return nil, fmt.Errorf("--project needs a registry (projects.json)")
		}
		e, ok := c.Registry.Projects[project]
		if !ok {
			return nil, fmt.Errorf("project %s is not in the registry (%s)", project, strings.Join(c.Registry.Keys(), ", "))
		}
		c.Project, c.App = project, e.App
		if profilePath == "" {
			profilePath = c.Registry.abs(e.Profile)
		}
	}
	if profilePath != "" {
		b, err := os.ReadFile(profilePath)
		if err != nil && !(project != "" && os.IsNotExist(err)) { // a new project has no profile yet: onboarding writes it
			return nil, err
		} else if err == nil {
			if err := json.Unmarshal(b, c); err != nil {
				return nil, fmt.Errorf("%s: %w", profilePath, err)
			}
		}
	}
	if c.Agent != "" && !filepath.IsAbs(c.Agent) { // a profile names the engine's agent (agent/agent.py), not the caller's folder
		c.Agent = filepath.Join(here, c.Agent)
	}
	if c.DeliverRepo == "" && c.Registry != nil && c.App != "" {
		c.DeliverRepo = c.Registry.RepoPath(c.App) // every app delivers to its own Hydra-<App> repo
	}
	if c.Registry != nil && c.App != "" {
		c.Home = expand(c.DeliverRepo) // ...and keeps everything it produces there too
		c.applyHome(defOut, defAppMap)
		c.seedWorking()
	}
	fs.String("profile", "", "project profile JSON (profiles/<name>.json)")
	fs.String("project", "", "registered Jira project key (projects.json): the profile and the repo follow from it")
	fs.String("registry", "", "projects.json (default: $HYDRA_HOME or ~/.hydra)")
	fs.StringVar(&c.Out, "out", c.Out, "run record, cases and bundles")
	fs.StringVar(&c.ToolsDir, "tools", c.ToolsDir, "directory with render_pytest.py and run_generated.py")
	fs.StringVar(&c.AppMap, "appmap", c.AppMap, "locators confirmed on the real app, one <App>.json each")
	fs.StringVar(&c.Python, "python", c.Python, "python with playwright installed")
	fs.StringVar(&c.App, "app", c.App, "app folder name in the framework layout")
	fs.StringVar(&c.Lang, "lang", c.Lang, "language of the cases")
	fs.StringVar(&c.PortalURL, "base-url", c.PortalURL, "app under test; without it bundles are written but not verified")
	fs.StringVar(&c.Agent, "agent", c.Agent, "path to agent.py (T3); empty = no model tier")
	fs.StringVar(&c.Model, "model", c.Model, "LM Studio model for T3")
	fs.IntVar(&c.MaxTurns, "max-turns", c.MaxTurns, "hard budget for T3")
	fs.StringVar(&c.LoginFile, "login", c.LoginFile, "crawl login steps (values are ENV: tokens)")
	fs.StringVar(&c.EnvFile, "env-file", c.EnvFile, "the framework's .env, to resolve ENV: tokens")
	fs.BoolVar(&c.SafeClicks, "safe-clicks", c.SafeClicks, "crawl: open comboboxes/tabs to record options")
	fs.BoolVar(&c.AllowWrites, "allow-writes", c.AllowWrites, "let tests send real writes (default: read-only safety net)")
	fs.StringVar(&c.Trigger, "trigger", "", "why this run happens, kept in the execution log (deploy, nightly...; default: the command)")
	fs.StringVar(&c.AppVersion, "app-version", "", "the build under test (commit, tag, deploy id), kept in the execution log")
	fs.BoolVar(&c.Show, "show", false, "for people watching: a visible, slowed-down browser; deliver also writes and opens the HTML report")
	return c, nil
}

// argValue finds "--name v" or "--name=v" in args before flag parsing (the values become the flag defaults).
func argValue(args []string, name string) string {
	for i, a := range args {
		a = strings.TrimLeft(a, "-")
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// pollMulti: with a registry and no --project/--profile, one pass over every registered project (or the one a
// --only key belongs to) through a single queue, so the cheap work of every project goes first.
func pollMulti(args []string) (handled bool, code int) {
	if argValue(args, "project") != "" || argValue(args, "profile") != "" {
		return false, 0
	}
	regPath := argValue(args, "registry")
	if regPath == "" {
		regPath = defaultRegistry()
	}
	reg, err := LoadRegistry(regPath)
	if err != nil {
		return false, 0
	}
	fs := flag.NewFlagSet("poll", flag.ExitOnError)
	fs.String("registry", "", "")
	only, intent := fs.String("only", "", ""), fs.String("intent", "", "")
	force, asJSON := fs.Bool("force", false, ""), fs.Bool("json", false, "")
	modelCases := fs.Int("model-cases", reg.ModelCases(), "")
	trigger, appVersion := fs.String("trigger", "", ""), fs.String("app-version", "", "")
	show := fs.Bool("show", false, "")
	fs.Parse(args)
	jsonOut = *asJSON
	keys := reg.Keys()
	if *only != "" {
		k, ok := reg.ProjectFor(*only)
		if !ok {
			fmt.Fprintf(os.Stderr, "hydra: no registered project takes %s (registry key or profile jiraProject; registered: %s)\n", *only, strings.Join(reg.Keys(), ", "))
			return true, 1
		}
		keys = []string{k}
	}
	var cfgs []*Config
	for _, k := range keys {
		cfg, err := cfgFlags(flag.NewFlagSet("poll-"+k, flag.ContinueOnError), []string{"--project", k, "--registry", regPath})
		if err != nil {
			fmt.Fprintf(os.Stderr, "hydra: %s: %v\n", k, err)
			code = 1
			continue
		}
		cfg.Command, cfg.Trigger, cfg.AppVersion, cfg.Show = "poll", *trigger, *appVersion, *show
		if !cfg.hasAddon("ploy") { // a Labs-only team has no case source for the pipeline to poll
			fmt.Fprintf(os.Stderr, "hydra: %s: skipped, the ploy add-on is not enabled\n", k)
			continue
		}
		cfgs = append(cfgs, cfg)
	}
	gated, err := Poll(cfgs, PollOpts{Only: *only, Force: *force, Intent: *intent, ModelCases: *modelCases})
	if err != nil {
		fmt.Fprintln(os.Stderr, "hydra:", err)
		code = 1
	}
	if gated && code == 0 {
		code = 3
	}
	return true, code
}

var jsonOut bool

// oneCase: "automate KEY [flags]" -> the poll arguments that build (or run) exactly that case, now.
func oneCase(intent string, args []string) ([]string, error) {
	key, rest := "", []string{}
	for _, a := range args {
		if k := strings.ToUpper(a); key == "" && !strings.HasPrefix(a, "-") && caseKey.MatchString(k) {
			key = k
		} else {
			rest = append(rest, a)
		}
	}
	if key == "" {
		return nil, fmt.Errorf("usage: hydra %s <CASE-KEY> [--project KEY]   e.g. hydra %s DWQ-L1", intent, intent)
	}
	return append(rest, "--only", key, "--intent", intent), nil
}

func report(r Run) {
	if jsonOut {
		b, _ := json.Marshal(r)
		fmt.Println(string(b))
		return
	}
	fmt.Printf("%-10s %-8s %-12s %-13s tokens=%d %dms\n", r.Key, r.Intent, r.Tier, r.Status, r.Tokens, r.Millis)
	if r.Title != "" {
		fmt.Println("           " + r.Title)
	}
	for _, d := range r.Detail {
		fmt.Println("           " + d)
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: hydra poll|run [flags]")
		os.Exit(2)
	}
	// the pipeline's secrets (Jira, chat), as n8n/start.sh loads them, so a plain terminal works the same
	loadHydraEnv("~/.hydra.env", filepath.Join(engineDir(), "..", ".hydra.env"))
	if os.Args[1] == "automate" || os.Args[1] == "execute" { // hydra automate DWQ-L1: one case, its project found from its key
		args, err := oneCase(os.Args[1], os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "hydra:", err)
			os.Exit(2)
		}
		os.Args = append([]string{os.Args[0], "poll"}, args...)
	}
	if reg, err := LoadRegistry(defaultRegistry()); err == nil { // hydra DWQ pages: the project first
		if args, ok := projectPagesArgs(reg, os.Args[1:]); ok {
			os.Args = append([]string{os.Args[0]}, args...)
		}
	}
	if os.Args[1] == "poll" {
		if handled, code := pollMulti(os.Args[2:]); handled {
			os.Exit(code)
		}
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	cfg, err := cfgFlags(fs, os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "hydra:", err)
		os.Exit(1)
	}
	cfg.Command = os.Args[1]
	switch os.Args[1] {
	case "run":
		key, intent, htmlPath, summary := fs.String("key", "", ""), fs.String("intent", "automate", "automate|execute"), fs.String("html", "", "rendered description"), fs.String("summary", "", "")
		fs.Parse(os.Args[2:])
		if *htmlPath != "" {
			b, e := os.ReadFile(*htmlPath)
			if e != nil {
				err = e
				break
			}
			if _, err = cfg.Ingest(Issue{Key: *key, Summary: *summary, HTML: string(b)}); err != nil {
				break
			}
		}
		r := cfg.Route(*key, *intent)
		report(r)
		if r.Status == "failed" {
			os.Exit(1)
		}
	case "crawl":
		watch, headed := fs.String("watch", "", "serve a live view of the crawl, e.g. :8099"), fs.Bool("headed", false, "show the real browser")
		fs.BoolVar(&cfg.StoreCrawl, "store", cfg.StoreCrawl, "after the crawl, store it in the app's repo (apps/<App>/crawl/) on a review branch")
		fs.BoolVar(&cfg.RecordVideo, "video", cfg.RecordVideo, "record the crawl as a .webm video (out/hydra/crawl/videos)")
		fs.IntVar(&cfg.SlowMS, "slow", cfg.SlowMS, "reveal elements one at a time, this many ms apart (for demos)")
		fs.Parse(os.Args[2:])
		if !cfg.hasAddon("labs") {
			err = fmt.Errorf("crawling is part of the labs add-on, which is not enabled for %s (profile: addons)", cfg.App)
			break
		}
		err = cfg.Crawl(*watch, *headed)
		if err == nil && cfg.StoreCrawl {
			var st Stored
			if st, err = cfg.SaveCrawl(); err == nil {
				b, _ := json.MarshalIndent(st, "", "  ")
				fmt.Println(string(b))
			}
		}
		if err == nil && *watch != "" {
			fmt.Println("viewer still up; Ctrl-C to stop")
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
			<-sig
		}
	case "record": // a person does one action by hand while this watches what the page shows before and after
		page := fs.String("page", "", "the page to watch, e.g. /cobro_ordenes")
		fs.Parse(os.Args[2:])
		if err = cfg.requireHome(); err != nil {
			break
		}
		if *page == "" {
			err = fmt.Errorf("hydra record needs --page (e.g. --page /cobro_ordenes)")
			break
		}
		var out string
		if out, err = cfg.runRecorder(*page); err != nil {
			break
		}
		fmt.Printf("then: hydra design --project %s --page %s --record %s\n", cfg.Project, *page, out)
	case "design": // stage 0: a requirement in, drafted cases out; Jira only from a reviewed run, after a yes
		from, story := fs.String("from", "", "requirement as a text file"), fs.String("story", "", "requirement as a Jira story key")
		max := fs.Int("max", 3, "most cases to draft")
		create := fs.String("create", "", "create in Jira the drafts that passed in a saved run: its folder, or \"last\"")
		parent, issueType := fs.String("parent", "", "Jira issue the drafts go under (e.g. DWQ-129)"), fs.String("type", "Task", "Jira issue type of the drafts")
		yes := fs.Bool("yes", false, "with --create: no confirmation prompt")
		save := fs.String("save", "", "write the drafts that passed in a saved run into cases/: its folder, or \"last\"")
		plain := fs.Bool("plain", false, "comparison: draft with no drafting rules and no planning call (the checks still run)")
		noStates := fs.Bool("no-states", false, "comparison: draft without the observed states from the exploration")
		page := fs.String("page", "", "the page a spine is for, e.g. /cobro (with --describe or --answer)")
		describe := fs.String("describe", "", "describe the page in any words (or @file): its items become the spine, checked against the crawl")
		answer := fs.String("answer", "", "answer one question of the page's spine: ID=choice (e.g. S3=Liverpool)")
		recordFile := fs.String("record", "", "a recording from hydra record: its changes become choices for the page's result")
		reopen := fs.String("reopen", "", "ask one answered item of the page's spine again, with fresh choices from the crawl (e.g. S1)")
		fs.Parse(os.Args[2:])
		if err = cfg.requireHome(); err != nil {
			break
		}
		if *describe != "" || *answer != "" || *recordFile != "" || *reopen != "" {
			if *page == "" {
				err = fmt.Errorf("--describe and --answer need --page (e.g. --page /cobro)")
				break
			}
			if *recordFile != "" {
				s, e := cfg.RecordSpine(*page, expand(*recordFile))
				if e != nil {
					err = e
					break
				}
				cfg.printSpine(s)
				break
			}
			if *reopen != "" {
				s, e := cfg.ReopenSpine(*page, strings.TrimSpace(*reopen))
				if e != nil {
					err = e
					break
				}
				cfg.printSpine(s)
				break
			}
			if *describe != "" {
				text := *describe
				if strings.HasPrefix(text, "@") {
					b, e := os.ReadFile(expand(text[1:]))
					if e != nil {
						err = e
						break
					}
					text = string(b)
				}
				s, e := cfg.BuildSpine(*page, strings.TrimSpace(text))
				if e != nil {
					err = e
					break
				}
				cfg.printSpine(s)
				break
			}
			id, val, ok := strings.Cut(*answer, "=")
			if !ok {
				err = fmt.Errorf("--answer takes ID=choice, e.g. --answer S3=Liverpool")
				break
			}
			s, e := cfg.AnswerSpine(*page, strings.TrimSpace(id), val)
			if e != nil {
				err = e
				break
			}
			cfg.printSpine(s)
			break
		}
		cfg.PlainDrafts = *plain
		cfg.NoStates = *noStates
		var d Design
		if *save != "" {
			if d, err = cfg.LoadDesign(*save); err != nil {
				break
			}
			keys, e := cfg.saveDrafts(&d)
			if e != nil {
				err = e
				break
			}
			if err = writeJSON(filepath.Join(d.Dir, "design.json"), d); err != nil {
				break
			}
			if len(keys) == 0 {
				fmt.Println("nothing to save: no draft in that run passed, or all are saved already")
			} else {
				fmt.Printf("saved %d case(s) in %s: %s\n", len(keys), cfg.localCaseDir(), strings.Join(keys, ", "))
			}
			break
		}
		if *create == "" {
			req, src, e := requirementText(*from, *story)
			if e != nil {
				err = e
				break
			}
			if d, err = cfg.Design(req, src, *max); err == nil {
				printDesign(d)
				fmt.Println("Read the drafts; to put the good ones in Jira: hydra design --project " + cfg.Project + " --create last --parent <ISSUE>")
			}
			break
		}
		if d, err = cfg.LoadDesign(*create); err != nil {
			break
		}
		printDesign(d)
		ok := 0
		for _, r := range d.Drafts {
			if r.OK && r.Issue == "" {
				ok++
			}
		}
		if ok == 0 {
			fmt.Println("nothing to create: no draft in that run passed, or all are already in Jira")
			break
		}
		if !*yes {
			fmt.Printf("Create %d draft(s) in Jira under %s, labeled hydra-draft? (y/N): ", ok, *parent)
			var a string
			fmt.Scanln(&a)
			if !strings.HasPrefix(strings.ToLower(a), "y") {
				fmt.Println("cancelled: nothing was created")
				break
			}
		}
		if err = cfg.createDrafts(&d, *parent, *issueType); err == nil {
			fmt.Println()
			printDesign(d)
		}
	case "board": // one page with every view of the project side by side (demos, onboarding)
		addr := fs.String("addr", "127.0.0.1:8090", "where to serve the page (localhost only)")
		fs.Parse(os.Args[2:])
		err = cfg.BoardUI(*addr)
	case "cases": // a local page to write the app's test cases (cases/<KEY>.md, committed) without opening the repo
		addr := fs.String("addr", "127.0.0.1:8098", "where to serve the page (localhost only)")
		fs.Parse(os.Args[2:])
		err = cfg.CasesUI(*addr)
	case "watch": // read-only: the live view of every stage this app's runs go through
		addr := fs.String("addr", ":8099", "where to serve the page")
		fs.Parse(os.Args[2:])
		err = cfg.Watch(*addr)
	case "playlist": // an ordered flow of cases with values passed forward: check it, or run it (testengine/PLAYLISTS.md)
		err = cfg.playlistCmd(os.Args[2:])
	case "map": // read-only: the site map of the app, and the gaps the built tests leave (--gaps, --page, --json)
		gaps, page, asJSON := fs.Bool("gaps", false, "only what no built test reaches"), fs.String("page", "", "one page, by path or URL"), fs.Bool("json", false, "machine-readable")
		fs.Parse(os.Args[2:])
		if cfg.App == "" && cfg.Registry != nil { // no project named: every project in the registry
			err = mapAllProjects(cfg.Registry, *gaps, *page, *asJSON)
		} else {
			err = cfg.printMap(*gaps, *page, *asJSON)
		}
	case "history": // read-only: every recorded execution of a project, or of one case
		key, last, asJSON := fs.String("key", "", "only this case"), fs.Int("last", 30, "newest N (0 = all)"), fs.Bool("json", false, "machine-readable")
		fs.Parse(os.Args[2:])
		printHistory(cfg.executions(*key), *last, *asJSON)
	case "init": // onboard a team by asking; nothing is written before the final yes
		answersPath, yes := fs.String("answers", "", "answers file {core, ploy, labs}: no questions for what it covers"), fs.Bool("yes", false, "no prompts: missing answers take their defaults, no confirmation")
		noPreview := fs.Bool("no-preview", false, "skip the one-page preview crawl")
		fs.Parse(os.Args[2:])
		err = runInit(cfg, *answersPath, *yes, *noPreview)
	case "status": // read-only, no Jira: what every tracked project looks like right now
		asJSON := fs.Bool("json", false, "machine-readable")
		fs.Parse(os.Args[2:])
		if cfg.Registry == nil {
			err = fmt.Errorf("status needs the registry (projects.json)")
			break
		}
		var all []ProjectStatus
		for _, k := range cfg.Registry.Keys() {
			pc, e := cfgFlags(flag.NewFlagSet("status-"+k, flag.ContinueOnError), []string{"--project", k, "--registry", filepath.Join(cfg.Registry.dir, "projects.json")})
			if e != nil {
				err = e
				break
			}
			all = append(all, pc.Status())
		}
		if err == nil {
			printStatus(all, *asJSON)
		}
	case "onboard":
		fs.Parse(os.Args[2:])
		if cfg.Registry == nil || cfg.Project == "" {
			err = fmt.Errorf("onboard needs --project KEY (registered in projects.json)")
			break
		}
		var o Onboarding
		if o, err = cfg.Registry.Onboard(cfg.Project, cfg); err == nil {
			b, _ := json.MarshalIndent(o, "", "  ")
			fmt.Println(string(b))
			if o.Gate != "" {
				os.Exit(3)
			}
		}
	case "remove": // unregister a project; its profile, and with --purge-repo its Hydra-<App> repo. Dry run unless --yes
		purge, yes := fs.Bool("purge-repo", false, "also delete the app's Hydra-<App> repo (only if clean)"), fs.Bool("yes", false, "actually remove (default: print what would go)")
		fs.Parse(os.Args[2:])
		if cfg.Registry == nil || cfg.Project == "" {
			err = fmt.Errorf("remove needs --project KEY (registered in projects.json)")
			break
		}
		var rm Removal
		if rm, err = cfg.Registry.Remove(cfg.Project, *purge, *yes); err == nil {
			b, _ := json.MarshalIndent(rm, "", "  ")
			fmt.Println(string(b))
			if !*yes {
				fmt.Println("dry run: nothing removed. Run again with --yes to remove.")
			}
		}
	case "show": // one case from cases/ and its latest recorded run: hydra show PQA-1 --project PQA
		key, rest := splitCaseKey(os.Args[2:])
		if key == "" {
			err = fmt.Errorf("usage: hydra show <CASE-KEY> [--project KEY]")
			break
		}
		sc, e := cfgFlags(flag.NewFlagSet("show", flag.ContinueOnError), rest)
		if e != nil {
			err = e
			break
		}
		var text string
		if text, err = sc.caseText(key); err == nil {
			fmt.Print(text)
		}
	case "suggest": // writes .env.suggested: the values a requirement needs, suggested where the crawl has them; never touches .env
		from := fs.String("from", "", "requirement as a text file")
		fs.Parse(os.Args[2:])
		req, _, e := requirementText(*from, "")
		if e != nil {
			err = e
			break
		}
		var out string
		if out, err = cfg.Suggest(req); err == nil {
			fmt.Printf("suggestions written to %s: check each value, then copy the ones you need into .env\n", out)
		}
	case "index": // the crawl's pages and names plus the local cases, as one small JSON file (what design reads to avoid repeats)
		fs.Parse(os.Args[2:])
		var ix Index
		if ix, err = cfg.BuildIndex(); err == nil {
			path := filepath.Join(cfg.Out, "index", cfg.App+".index.json")
			if err = writeJSON(path, ix); err == nil {
				fmt.Printf("%d page(s), %d case(s) indexed in %s\n", len(ix.Pages), len(ix.Cases), path)
			}
		}
	case "crawl-cases": // one smoke case per crawled page, written to out/crawl-cases for review (not run, not in cases/)
		fs.Parse(os.Args[2:])
		var n int
		if n, err = cfg.CrawlCases(filepath.Join(cfg.Out, "crawl-cases")); err == nil {
			fmt.Printf("%d smoke case(s) written to %s: review them, then move the good ones to cases/\n", n, filepath.Join(cfg.Out, "crawl-cases"))
		}
	case "announce": // backfill: comment on cases that were delivered before write-back existed
		post, keys := fs.Bool("post", false, "actually post (default: only print what would be posted)"), fs.String("keys", "", "comma-separated keys (default: every passing case)")
		fs.Parse(os.Args[2:])
		var on []string
		if *keys != "" {
			on = strings.Split(*keys, ",")
		}
		err = cfg.Announce(on, *post)
	case "deliver":
		only, exclude := fs.String("only", "", "comma-separated keys to deliver (default: every passing case)"), fs.String("exclude", "", "comma-separated keys to leave out")
		fs.StringVar(&cfg.DeliverRepo, "repo", cfg.DeliverRepo, "framework repo that receives the tests")
		fs.IntVar(&cfg.StabilityRuns, "runs", cfg.StabilityRuns, "consecutive passes in the real framework a case needs (stability gate)")
		fs.Parse(os.Args[2:])
		ex := map[string]bool{}
		for _, k := range strings.Split(*exclude, ",") {
			ex[strings.TrimSpace(k)] = true
		}
		var on []string
		if *only != "" {
			on = strings.Split(*only, ",")
		}
		var d Delivery
		if d, err = cfg.Deliver(on, ex); err == nil {
			b, _ := json.MarshalIndent(d, "", "  ")
			fmt.Println(string(b))
			if d.Report != "" {
				exec.Command("open", d.Report).Start() // macOS; elsewhere the path above is enough
			}
			cfg.writeBack(d)
			if d.Gate != "" {
				os.Exit(3) // distinct from 1 (error): the pipeline worked and is asking a person
			}
		}
	case "poll":
		jql := fs.String("jql", cfg.JQL, "which issues to look at (profile: jql)")
		comment := fs.Bool("comment", cfg.JiraComments, "post outcomes that need a person to the issue (off until results are trusted)")
		intent, only, force, asJSON := fs.String("intent", "", "with --only: treat the issue as automate|execute even without the label"), fs.String("only", "", "process just this issue key (for a manual trigger)"), fs.Bool("force", false, "ignore the seen-state: run it again"), fs.Bool("json", false, "one JSON object per run (for n8n)")
		fs.BoolVar(&cfg.RecordVideo, "video", false, "with --only: save a .webm of the verification run (out/hydra/verify/videos), for demos")
		modelCases := fs.Int("model-cases", 1, "cases that need the model allowed per poll; the rest wait for the next one")
		if cfg.Registry != nil {
			*modelCases = cfg.Registry.ModelCases()
		}
		fs.Parse(os.Args[2:])
		jsonOut = *asJSON
		gated, perr := Poll([]*Config{cfg}, PollOpts{JQL: *jql, Comment: *comment, Only: *only, Force: *force, Intent: *intent, ModelCases: *modelCases})
		err = perr
		if gated && err == nil {
			os.Exit(3)
		}
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hydra:", err)
		os.Exit(1)
	}
}
