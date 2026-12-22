package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*m = append(*m, part)
		}
	}
	return nil
}

func usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `usage: check-benchmark-budgets --config FILE --metrics FILE [--metrics FILE...] [--fail-soft]
       check-benchmark-budgets --validate-config --config FILE [--config FILE...]

Evaluate benchmark JSONL metrics (see docs/contributing/benchmarks.md "Structured metrics
output") against a machine-readable budget config (YAML or JSON).

Flags:
  --config FILE       budget config; repeatable with --validate-config, exactly
                      one for evaluation
  --metrics FILE      captured JSONL metrics; repeatable (e.g. multiple full-run
                      sample files); comma-separated paths are also accepted
  --validate-config   validate config structure only (no benchmark run needed)
  --fail-soft         exit nonzero on soft budget violations as well as hard
                      failures (config policy.softViolations=fail also enables)
  -h, --help          show this help

Exit codes:
  0  all hard checks passed (soft budgets may have warned unless --fail-soft)
  1  hard invariant/budget violation, missing required benchmark, or soft
     violation with --fail-soft
  2  usage, config, or metrics input error
`)
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-benchmark-budgets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { usage(stderr) }
	var configs, metrics multiFlag
	var validate, failSoft bool
	fs.Var(&configs, "config", "budget config file (repeatable with --validate-config)")
	fs.Var(&metrics, "metrics", "benchmark JSONL metrics file (repeatable)")
	fs.BoolVar(&validate, "validate-config", false, "validate config structure only")
	fs.BoolVar(&failSoft, "fail-soft", false, "fail on soft budget violations")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "check-benchmark-budgets: unexpected positional arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if len(configs) == 0 {
		_, _ = fmt.Fprintln(stderr, "check-benchmark-budgets: at least one --config is required")
		return 2
	}

	if validate {
		if len(metrics) > 0 {
			_, _ = fmt.Fprintln(stderr, "check-benchmark-budgets: --metrics cannot be used with --validate-config")
			return 2
		}
		for _, path := range configs {
			cfg, err := LoadConfig(path)
			if err != nil {
				fmt.Fprintf(stderr, "check-benchmark-budgets: config invalid: %v\n", err)
				return 2
			}
			fmt.Fprintf(stdout, "OK %s: profile=%s rules=%d comparisons=%d\n", path, cfg.Profile, len(cfg.Rules), len(cfg.Comparisons))
		}
		return 0
	}

	if len(configs) != 1 {
		fmt.Fprintf(stderr, "check-benchmark-budgets: evaluation requires exactly one --config (got %d)\n", len(configs))
		return 2
	}
	if len(metrics) == 0 {
		_, _ = fmt.Fprintln(stderr, "check-benchmark-budgets: at least one --metrics file is required")
		return 2
	}
	cfg, err := LoadConfig(configs[0])
	if err != nil {
		fmt.Fprintf(stderr, "check-benchmark-budgets: config invalid: %v\n", err)
		return 2
	}
	records, err := LoadRecords(metrics)
	if err != nil {
		fmt.Fprintf(stderr, "check-benchmark-budgets: metrics invalid: %v\n", err)
		return 2
	}
	report := Evaluate(cfg, records, failSoft)
	report.Print(stdout)
	if report.Failed() {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
