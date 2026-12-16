// Command exhibit-eval evaluates the built-in artifact agent: it runs a suite
// of artifact requests against one or more agent variants (model, system
// prompt, tools) and writes a comparison report. See docs/agent-evals.md.
//
//	exhibit-eval run [flags] evals/artifacts/suite.yaml
//	exhibit-eval report -o merged/ results/a results/b
//	exhibit-eval list evals/artifacts/suite.yaml
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/momja/exhibit-eval/internal/agenteval"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "promote":
		err = promote(os.Args[2:])
	case "evolve":
		err = run(os.Args[2:], true)
	case "run":
		err = run(os.Args[2:], false)
	case "report":
		err = report(os.Args[2:])
	case "list":
		err = list(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "exhibit-eval:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `exhibit-eval — compare artifact-agent prompts, models and tools

  exhibit-eval run [flags] <suite.yaml>     run a suite and write a report
  exhibit-eval evolve [flags] <suite.yaml>  breed and compare role prompts
  exhibit-eval promote [flags] <search-dir> test one frozen nominee on reserved workflows
  exhibit-eval report -o <dir> <results>... merge result directories into one report
  exhibit-eval list <suite.yaml>            show a suite's variants and cases

Use "run -h", "evolve -h" or "promote -h" for flags. Guide: docs/agent-evals.md
`)
}

func run(args []string, evolve bool) error {
	name := "run"
	if evolve {
		name = "evolve"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	var search agenteval.Evolution
	var holdout, variants string
	if evolve {
		fs.StringVar(&variants, "base", "baseline", "one suite variant to evolve")
		fs.StringVar(&holdout, "holdout", "", "required comma-separated case IDs reserved for final comparison")
		fs.IntVar(&search.Generations, "generations", 2, "total training generations, including completed generations")
		fs.IntVar(&search.Population, "population", 5, "prompts per generation including control (4-11 with the default pool)")
		fs.StringVar(&search.PoolFile, "pool", "", "Markdown file of guidance paragraphs separated by blank lines")
		fs.Uint64Var(&search.Seed, "seed", 1, "random seed for local breeding")
		fs.BoolVar(&search.ModelMutation, "model-mutation", false, "ask the base model for one new prompt per generation after the first")
		fs.BoolVar(&search.Resume, "resume", false, "continue a checkpoint in -o")
		fs.BoolVar(&search.TrainOnly, "train-only", false, "defer held-out comparison and allow more generations")
	} else {
		fs.StringVar(&variants, "variants", "", "comma-separated variants to run (default all)")
	}
	out := fs.String("o", "", "results directory (default evals/results/<suite>-<timestamp>)")
	cases := fs.String("cases", "", "comma-separated cases to run (default all)")
	reps := fs.Int("reps", 0, "repetitions per variant and case (default from the suite)")
	parallel := fs.Int("parallel", 2, "conversations to run at once")
	adapter := fs.String("adapter", envOr("EXHIBIT_EVAL_ADAPTER", "exhibit-eval-adapter"), "local Exhibit adapter executable")
	piBin := fs.String("pi", envOr("PI_BIN", "pi"), "pi executable (the version pinned by Exhibit)")
	chromium := fs.String("chromium", "", `path to Chromium (auto-detected by default, "off" allowed without workflow cases)`)
	noJudge := fs.Bool("no-judge", false, "skip the model judge and keep required workflow players")
	envFile := fs.String("env-file", "", "KEY=VALUE file of API keys, read without putting keys on the command line")
	keepWork := fs.Bool("keep-work", false, "keep each variant's database and blobs under <results>/.work")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("%s takes one suite file", name)
	}
	suite, err := agenteval.LoadSuite(fs.Arg(0))
	if err != nil {
		return err
	}
	if err := suite.Filter(splitList(variants), splitList(*cases)); err != nil {
		return err
	}
	env, err := keyLookup(*envFile)
	if err != nil {
		return err
	}
	if *out == "" && search.Resume {
		return fmt.Errorf("-resume requires -o")
	}
	if *out == "" {
		*out = filepath.Join("evals", "results", suite.Name+"-"+time.Now().Format("20060102-150405"))
		if evolve {
			*out += "-evolve"
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	opt := agenteval.Options{
		Adapter: *adapter, OutDir: *out, PiBin: *piBin, Parallel: *parallel, Repetitions: *reps,
		Chromium: *chromium, NoJudge: *noJudge, KeepWork: *keepWork, Env: env, Log: os.Stderr,
	}
	if evolve {
		search.Holdout = splitList(holdout)
		return agenteval.Evolve(ctx, suite, opt, search)
	}
	res, err := agenteval.RunSuite(ctx, suite, opt)
	if err != nil {
		if res != nil {
			return fmt.Errorf("run incomplete (output in %s): %w", *out, err)
		}
		return err
	}
	fmt.Print(agenteval.Summarize(res).Markdown())
	abs, _ := filepath.Abs(*out)
	fmt.Fprintf(os.Stderr, "\nreport: %s\n", filepath.Join(abs, "report.html"))
	return nil
}

func keyLookup(file string) (func(string) string, error) {
	if file == "" {
		return os.Getenv, nil
	}
	values, err := readEnvFile(file)
	if err != nil {
		return nil, err
	}
	return func(k string) string {
		if v, ok := values[k]; ok {
			return v
		}
		return os.Getenv(k)
	}, nil
}

func promote(args []string) error {
	fs := flag.NewFlagSet("promote", flag.ContinueOnError)
	var p agenteval.Promotion
	var opt agenteval.Options
	fs.StringVar(&p.Config, "config", "evals/reserved/promotion.yaml", "YAML player and independent visual judges")
	fs.BoolVar(&p.DryRun, "dry-run", false, "check the search and print the plan without model calls or writes")
	fs.BoolVar(&p.Resume, "resume", false, "resume an unfinished promotion with the same inputs")
	fs.IntVar(&opt.Repetitions, "reps", 3, "paired builds per task (minimum 3)")
	fs.IntVar(&opt.Parallel, "parallel", 2, "concurrent build conversations")
	fs.StringVar(&opt.Adapter, "adapter", envOr("EXHIBIT_EVAL_ADAPTER", "exhibit-eval-adapter"), "same Exhibit adapter as the search")
	fs.StringVar(&opt.PiBin, "pi", envOr("PI_BIN", "pi"), "Pi executable")
	fs.StringVar(&opt.Chromium, "chromium", "", "Chromium executable (required, auto-detected)")
	envFile := fs.String("env-file", "", "KEY=VALUE file of API keys")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("promote takes one completed search directory")
	}
	p.SearchDir = fs.Arg(0)
	opt.Log = os.Stderr
	env, err := keyLookup(*envFile)
	if err != nil {
		return err
	}
	opt.Env = env
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return agenteval.Promote(ctx, opt, p)
}

func report(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	out := fs.String("o", "", "directory to write the merged report into")
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		return fmt.Errorf("report takes one or more results directories")
	}
	dir := *out
	if dir == "" {
		if fs.NArg() > 1 {
			return fmt.Errorf("merging several results directories needs -o")
		}
		dir = fs.Arg(0)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	res, err := agenteval.LoadResults(dir, fs.Args()...)
	if err != nil {
		return err
	}
	if err := agenteval.WriteResults(dir, res); err != nil {
		return err
	}
	fmt.Print(agenteval.Summarize(res).Markdown())
	return nil
}

func list(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("list takes one suite file")
	}
	s, err := agenteval.LoadSuite(args[0])
	if err != nil {
		return err
	}
	fmt.Printf("%s — %s\n\nvariants:\n", s.Name, strings.TrimSpace(s.Description))
	for _, v := range s.Variants {
		extra := ""
		if v.SystemPromptFile != "" {
			extra += " role=" + v.SystemPromptFile
		}
		if v.SystemPromptAppend != "" {
			extra += " +append"
		}
		if len(v.ExcludeTools) > 0 {
			extra += " without=" + strings.Join(v.ExcludeTools, ",")
		}
		fmt.Printf("  %-24s %s/%s%s\n", v.Name, v.Provider, v.Model, extra)
	}
	fmt.Println("\ncases:")
	for _, c := range s.Cases {
		seed := ""
		if c.Seed != nil {
			seed = " seed=" + c.Seed.Source
		}
		if len(c.Workflow) > 0 {
			seed += fmt.Sprintf(" steps=%d", len(c.Workflow))
		}
		fmt.Printf("  %-24s bar=%s followups=%d requirements=%d%s\n", c.ID, c.Expect.Bar, len(c.Followups), len(c.Requirements), seed)
	}
	if s.Player != nil {
		fmt.Printf("\nplayer: %s/%s\n", s.Player.Provider, s.Player.Model)
	}
	if s.Judge != nil {
		fmt.Printf("\njudge: %s/%s\n", s.Judge.Provider, s.Judge.Model)
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// readEnvFile reads KEY=VALUE lines (an optional "export " prefix, quotes and
// # comments allowed). Values are never printed.
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	values := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		values[strings.TrimSpace(k)] = v
	}
	return values, sc.Err()
}
