package project

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/internal/store"
)

var sizeQuantityRE = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([bkmgtBKMGT])?$`)

func isValidName(name string) bool { return store.ValidName(name) }

// validateSemantics checks every cross-field and value rule that survives
// YAML decoding. It runs only when the structural pass found no type or
// decode errors, so zero values from a malformed scalar do not cascade into
// misleading missing-field errors.
func validateSemantics(p *Project, c *collector) {
	if p.APIVersion == "" {
		c.add("missing_required", "apiVersion", 0, fmt.Sprintf("apiVersion is required (use %q)", APIVersion))
	} else if p.APIVersion != APIVersion {
		c.add("invalid_value", "apiVersion", 0, fmt.Sprintf("unsupported apiVersion %q (use %q)", p.APIVersion, APIVersion))
	}
	if p.Kind == "" {
		c.add("missing_required", "kind", 0, fmt.Sprintf("kind is required (use %q)", Kind))
	} else if p.Kind != Kind {
		c.add("invalid_value", "kind", 0, fmt.Sprintf("unsupported kind %q (use %q)", p.Kind, Kind))
	}
	if strings.TrimSpace(p.Name) == "" {
		c.add("missing_required", "name", 0, "project name is required")
	} else if !isValidName(p.Name) {
		c.add("invalid_value", "name", 0, fmt.Sprintf("invalid project name %q: use a safe name without path separators or a leading dot", p.Name))
	}

	repos := map[string]bool{}
	for i := range p.Repos {
		r := &p.Repos[i]
		path := fmt.Sprintf("repos[%d]", i)
		if r.Name == "" {
			c.add("missing_required", path+".name", 0, "repository must declare a name")
			continue
		}
		if !isValidName(r.Name) {
			c.add("invalid_value", path+".name", 0, fmt.Sprintf("invalid repository name %q: use a safe name without path separators or a leading dot", r.Name))
			continue
		}
		if repos[r.Name] {
			c.add("duplicate_name", path+".name", 0, fmt.Sprintf("duplicate repository name %q", r.Name))
			continue
		}
		repos[r.Name] = true
	}

	images := map[string]string{}
	for i := range p.Images {
		im := &p.Images[i]
		path := fmt.Sprintf("images[%d]", i)
		validName := true
		if im.Name == "" {
			c.add("missing_required", path+".name", 0, "image must declare a name")
			validName = false
		} else if !isValidName(im.Name) {
			c.add("invalid_value", path+".name", 0, fmt.Sprintf("invalid image name %q: use a safe name without path separators or a leading dot", im.Name))
			validName = false
		} else if _, dup := images[im.Name]; dup {
			c.add("duplicate_name", path+".name", 0, fmt.Sprintf("duplicate image name %q", im.Name))
			validName = false
		}
		if im.Ref == "" {
			c.add("missing_required", path+".image", 0, fmt.Sprintf("image declaration %q must set image (the container image reference)", im.Name))
		} else if hasWhitespace(im.Ref) {
			c.add("invalid_value", path+".image", 0, fmt.Sprintf("invalid container image reference %q: image references must not contain whitespace", im.Ref))
		}
		if validName {
			images[im.Name] = im.Ref
		}
	}

	inputs := map[string]Input{}
	for i := range p.Inputs {
		in := &p.Inputs[i]
		path := fmt.Sprintf("inputs[%d]", i)
		validName := true
		if in.Name == "" {
			c.add("missing_required", path+".name", 0, "input must declare a name")
			validName = false
		} else if !shIdent.MatchString(in.Name) || in.Name == "out" {
			c.add("invalid_name", path+".name", 0, fmt.Sprintf("invalid input name %q: input names must be shell identifiers and must not be \"out\"", in.Name))
			validName = false
		} else if _, dup := inputs[in.Name]; dup {
			c.add("duplicate_name", path+".name", 0, fmt.Sprintf("duplicate input name %q", in.Name))
			validName = false
		}
		validateInputRepos(*in, path, repos, c)
		validateInputExtras(*in, path, c)
		ci := toClientInput(*in)
		if err := validateInputSides(&ci, ""); err != nil {
			c.add("invalid_input", path, 0, fmt.Sprintf("input %q: %v", in.Name, err))
		}
		if validName {
			inputs[in.Name] = *in
		}
	}

	resources := map[string]Resource{}
	for i := range p.Resources {
		r := &p.Resources[i]
		path := fmt.Sprintf("resources[%d]", i)
		validName := true
		if r.Name == "" {
			c.add("missing_required", path+".name", 0, "resource profile must declare a name")
			validName = false
		} else if !isValidName(r.Name) {
			c.add("invalid_value", path+".name", 0, fmt.Sprintf("invalid resource profile name %q: use a safe name without path separators or a leading dot", r.Name))
			validName = false
		} else if _, dup := resources[r.Name]; dup {
			c.add("duplicate_name", path+".name", 0, fmt.Sprintf("duplicate resource profile name %q", r.Name))
			validName = false
		}
		validateResourceProfile(*r, path, c)
		if validName {
			resources[r.Name] = *r
		}
	}

	secrets := map[string]int{}
	for i := range p.Secrets {
		s := &p.Secrets[i]
		path := fmt.Sprintf("secrets[%d]", i)
		if s.Name == "" {
			c.add("missing_required", path+".name", 0, "secret declaration must declare a name")
			continue
		}
		if !isValidName(s.Name) {
			c.add("invalid_secret", path+".name", 0, fmt.Sprintf("invalid secret name %q: use a safe name without path separators or a leading dot", s.Name))
			continue
		}
		if _, dup := secrets[s.Name]; dup {
			c.add("duplicate_name", path+".name", 0, fmt.Sprintf("duplicate secret name %q", s.Name))
			continue
		}
		secrets[s.Name] = i
	}

	if len(p.Pipelines) == 0 {
		c.add("missing_required", "pipelines", 0, "project must declare at least one pipeline")
	}
	for i := range p.Pipelines {
		pl := &p.Pipelines[i]
		path := fmt.Sprintf("pipelines[%d]", i)
		if pl.Name == "" {
			c.add("missing_required", path+".name", 0, "pipeline must declare a name")
		} else if !isValidName(pl.Name) {
			c.add("invalid_value", path+".name", 0, fmt.Sprintf("invalid pipeline name %q: use a safe name without path separators or a leading dot", pl.Name))
		} else {
			for j := range i {
				if p.Pipelines[j].Name == pl.Name {
					c.add("duplicate_name", path+".name", 0, fmt.Sprintf("duplicate pipeline name %q", pl.Name))
					break
				}
			}
			if repos[pl.Name] {
				c.add("duplicate_name", path+".name", 0, fmt.Sprintf("pipeline name %q collides with a declared repo of the same name (a pipeline's output repository is named after the pipeline)", pl.Name))
			}
		}

		if pl.Image == "" {
			c.add("missing_required", path+".image", 0, fmt.Sprintf("pipeline %q must reference an image (declare it under images and set image: <name>)", pl.Name))
		} else if _, ok := images[pl.Image]; !ok {
			c.add("missing_reference", path+".image", 0,
				fmt.Sprintf("pipeline %q references unknown image %q; declare it under images", pl.Name, pl.Image))
		}

		if pl.Spout != nil {
			if pl.Input != "" {
				c.add("invalid_pipeline", path+".input", 0, fmt.Sprintf("pipeline %q is a spout and cannot declare an input", pl.Name))
			}
			if m := pl.Spout.Marker; m != "" {
				for _, ch := range m {
					if ch == '*' || ch == '?' || ch == '[' || ch == ']' {
						c.add("invalid_pipeline", path+".spout.marker", 0, fmt.Sprintf("invalid marker name %q: markers must not contain glob metacharacters", m))
						break
					}
				}
			}
		} else if pl.Input == "" {
			c.add("missing_required", path+".input", 0, fmt.Sprintf("pipeline %q must reference an input (declare it under inputs and set input: <name>)", pl.Name))
		} else if in, ok := inputs[pl.Input]; !ok {
			c.add("missing_reference", path+".input", 0,
				fmt.Sprintf("pipeline %q references unknown input %q; declare it under inputs", pl.Name, pl.Input))
		} else {
			checkInputSelfReference(in, pl.Input, path+".input", pl.Name, c)
		}

		if pl.Resources != "" {
			if _, ok := resources[pl.Resources]; !ok {
				c.add("missing_reference", path+".resources", 0,
					fmt.Sprintf("pipeline %q references unknown resource profile %q; declare it under resources", pl.Name, pl.Resources))
			}
		}

		for j := range pl.Secrets {
			checkSecretBinding(pl.Secrets[j], fmt.Sprintf("%s.secrets[%d]", path, j), secrets, c)
		}

		if len(pl.Env) > 0 {
			keys := make([]string, 0, len(pl.Env))
			for k := range pl.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				envPath := path + ".env." + k
				if !shIdent.MatchString(k) {
					c.add("invalid_env", envPath, 0, fmt.Sprintf("environment variable %q is not a valid shell identifier", k))
				} else if isReservedEnv(k) {
					c.add("invalid_env", envPath, 0, fmt.Sprintf("environment variable %q is reserved by the system", k))
				}
			}
		}

		durs := map[string]time.Duration{}
		for _, tc := range []struct {
			field string
			value string
		}{
			{"datumTimeout", pl.DatumTimeout},
			{"jobTimeout", pl.JobTimeout},
			{"queueTimeout", pl.QueueTimeout},
			{"placementTimeout", pl.PlacementTimeout},
			{"preparationTimeout", pl.PreparationTimeout},
			{"evaluationTimeout", pl.EvaluationTimeout},
			{"publicationTimeout", pl.PublicationTimeout},
			{"totalTimeout", pl.TotalTimeout},
		} {
			if tc.value == "" {
				continue
			}
			d, err := time.ParseDuration(tc.value)
			if err != nil || d <= 0 {
				c.add("invalid_pipeline", path+"."+tc.field, 0,
					fmt.Sprintf("pipeline %q %s %q is not a positive duration (examples: 30s, 5m)", pl.Name, tc.field, tc.value))
				continue
			}
			durs[tc.field] = d
		}
		if total, ok := durs["totalTimeout"]; ok {
			for _, field := range []string{"jobTimeout", "queueTimeout", "placementTimeout", "preparationTimeout", "evaluationTimeout", "publicationTimeout"} {
				if d, set := durs[field]; set && d > total {
					c.add("invalid_pipeline", path+"."+field, 0,
						fmt.Sprintf("pipeline %q %s exceeds totalTimeout %q", pl.Name, field, pl.TotalTimeout))
				}
			}
		}

		if pl.AcceptReturnCode < 0 {
			c.add("invalid_pipeline", path+".acceptReturnCode", 0, "acceptReturnCode must not be negative")
		}
		if pl.DatumTries < 0 {
			c.add("invalid_pipeline", path+".datumTries", 0, "datumTries must not be negative")
		}
		if pl.MaxQueueSize < 0 {
			c.add("invalid_pipeline", path+".maxQueueSize", 0, "maxQueueSize must not be negative")
		}
		if pl.Parallelism != nil {
			par := pl.Parallelism
			if par.Constant < 0 {
				c.add("invalid_pipeline", path+".parallelism.constant", 0, "parallelism constant must not be negative")
			}
			if math.IsNaN(par.Coefficient) || math.IsInf(par.Coefficient, 0) || par.Coefficient < 0 {
				c.add("invalid_pipeline", path+".parallelism.coefficient", 0, "parallelism coefficient must be a finite non-negative number")
			}
			if par.Constant != 0 && par.Coefficient != 0 {
				c.add("invalid_pipeline", path+".parallelism", 0, "cannot specify both a constant and a coefficient of parallelism")
			}
		}
		if pl.ChunkSpec != nil {
			if pl.ChunkSpec.Number < 0 {
				c.add("invalid_pipeline", path+".chunkSpec.number", 0, "chunkSpec number must not be negative")
			}
			if pl.ChunkSpec.SizeBytes < 0 {
				c.add("invalid_pipeline", path+".chunkSpec.sizeBytes", 0, "chunkSpec sizeBytes must not be negative")
			}
		}
		if pl.PodSpec != "" && !json.Valid([]byte(pl.PodSpec)) {
			c.add("invalid_pipeline", path+".podSpec", 0, "podSpec must be a valid JSON document")
		}
		if pl.PodPatch != "" {
			if !json.Valid([]byte(pl.PodPatch)) {
				c.add("invalid_pipeline", path+".podPatch", 0, "podPatch must be a valid JSON document (an RFC 6902 operation list)")
			} else {
				var ops []json.RawMessage
				if err := json.Unmarshal([]byte(pl.PodPatch), &ops); err != nil {
					c.add("invalid_pipeline", path+".podPatch", 0, "podPatch must be a JSON array of RFC 6902 operations")
				}
			}
		}

		if pl.Service != nil {
			svc := pl.Service
			if pl.Spout != nil {
				c.add("invalid_pipeline", path+".service", 0, fmt.Sprintf("pipeline %q cannot be both a service and a spout", pl.Name))
			}
			if pl.Standby {
				c.add("invalid_pipeline", path+".standby", 0, fmt.Sprintf("service pipeline %q cannot be standby", pl.Name))
			}
			if svc.InternalPort <= 0 || svc.InternalPort > 65535 {
				c.add("invalid_pipeline", path+".service.internalPort", 0, "a service pipeline must declare a valid internalPort (1-65535)")
			}
			if svc.ExternalPort <= 0 || svc.ExternalPort > 65535 {
				c.add("invalid_pipeline", path+".service.externalPort", 0, "a service pipeline must declare a valid externalPort (1-65535)")
			}
			if pl.Parallelism != nil && pl.Parallelism.Constant > 1 {
				c.add("invalid_pipeline", path+".parallelism", 0, "a service pipeline runs one long-lived process (parallelism 1)")
			}
		}

		if pl.Egress != nil {
			if err := validateEgressURL(pl.Egress.URL); err != nil {
				c.add("invalid_pipeline", path+".egress.url", 0, err.Error())
			}
		}
		if pl.Requires != nil {
			checkRequires(*pl.Requires, path+".requires", *pl, c)
		}

		if pl.Quality != nil {
			validateQuality(pl, path+".quality", repos, c)
		}
	}
}

func validateInputExtras(in Input, path string, c *collector) {
	if in.Trigger != nil && in.Trigger.SizeBytes <= 0 {
		c.add("invalid_input", path+".trigger.sizeBytes", 0, "size trigger sizeBytes must be a positive integer")
	}
	for _, comb := range []struct {
		name    string
		members []Input
	}{
		{"cross", in.Cross},
		{"join", in.Join},
		{"group", in.Group},
		{"union", in.Union},
	} {
		for i := range comb.members {
			validateInputExtras(comb.members[i], fmt.Sprintf("%s.%s[%d]", path, comb.name, i), c)
		}
	}
}

func checkInputSelfReference(in Input, inputName, path, pipelineName string, c *collector) {
	if len(in.Union) > 0 {
		for i := range in.Union {
			checkInputSelfReference(in.Union[i], inputName, fmt.Sprintf("%s.union[%d]", path, i), pipelineName, c)
		}
		return
	}
	for _, comb := range []struct {
		name    string
		members []Input
	}{
		{"cross", in.Cross},
		{"join", in.Join},
		{"group", in.Group},
	} {
		for i := range comb.members {
			checkInputSelfReference(comb.members[i], inputName, fmt.Sprintf("%s.%s[%d]", path, comb.name, i), pipelineName, c)
		}
	}
	if in.Cron != "" || in.Git != nil {
		return
	}
	if in.Repo != "" && in.Repo == pipelineName {
		c.add("invalid_input", path, 0,
			fmt.Sprintf("pipeline %q cannot have its own output as an input (input %q consumes repo %q)", pipelineName, inputName, in.Repo))
	}
}

func validateResourceProfile(r Resource, path string, c *collector) {
	declared := false
	var reqCPU, limCPU *float64
	var reqMem, limMem *sizeValue

	if r.Requests != nil {
		if r.Requests.CPU != nil {
			declared = true
			if !validCPU(*r.Requests.CPU) {
				c.add("invalid_resource", path+".requests.cpu", 0,
					fmt.Sprintf("cpu quantity %g is invalid; use a finite number of cores greater than 0 (for example 1 or 0.5)", *r.Requests.CPU))
			} else {
				reqCPU = r.Requests.CPU
			}
		}
		if r.Requests.Memory != nil {
			declared = true
			if v, ok := parseSizeQuantity(*r.Requests.Memory); !ok {
				c.add("invalid_resource", path+".requests.memory", 0, invalidSizeMessage("memory", *r.Requests.Memory))
			} else {
				reqMem = &v
			}
		}
		if r.Requests.Disk != nil {
			declared = true
			if _, ok := parseSizeQuantity(*r.Requests.Disk); !ok {
				c.add("invalid_resource", path+".requests.disk", 0, invalidSizeMessage("disk", *r.Requests.Disk))
			}
		}
		if r.Requests.GPU != nil {
			declared = true
			if *r.Requests.GPU < 0 {
				c.add("invalid_resource", path+".requests.gpu", 0,
					fmt.Sprintf("gpu quantity %d is invalid; use a non-negative integer device count (for example 1)", *r.Requests.GPU))
			}
		}
	}
	if r.Limits != nil {
		if r.Limits.CPU != nil {
			declared = true
			if !validCPU(*r.Limits.CPU) {
				c.add("invalid_resource", path+".limits.cpu", 0,
					fmt.Sprintf("cpu quantity %g is invalid; use a finite number of cores greater than 0 (for example 1 or 0.5)", *r.Limits.CPU))
			} else {
				limCPU = r.Limits.CPU
			}
		}
		if r.Limits.Memory != nil {
			declared = true
			if v, ok := parseSizeQuantity(*r.Limits.Memory); !ok {
				c.add("invalid_resource", path+".limits.memory", 0, invalidSizeMessage("memory", *r.Limits.Memory))
			} else {
				limMem = &v
			}
		}
	}
	if !declared {
		c.add("missing_required", path, 0, fmt.Sprintf("resource profile %q must declare at least one request or limit", r.Name))
		return
	}
	if reqCPU != nil && limCPU != nil && *reqCPU > *limCPU {
		c.add("invalid_resource", path+".requests.cpu", 0,
			fmt.Sprintf("cpu request %g exceeds cpu limit %g", *reqCPU, *limCPU))
	}
	if reqMem != nil && limMem != nil && reqMem.bytes > limMem.bytes {
		c.add("invalid_resource", path+".requests.memory", 0,
			fmt.Sprintf("memory request %s exceeds memory limit %s", reqMem.raw, limMem.raw))
	}
}

func validCPU(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

type sizeValue struct {
	raw   string
	bytes float64
}

func parseSizeQuantity(s string) (sizeValue, bool) {
	m := sizeQuantityRE.FindStringSubmatch(s)
	if m == nil {
		return sizeValue{}, false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 {
		return sizeValue{}, false
	}
	var mult float64
	switch strings.ToLower(m[2]) {
	case "", "b":
		mult = 1
	case "k":
		mult = 1 << 10
	case "m":
		mult = 1 << 20
	case "g":
		mult = 1 << 30
	case "t":
		mult = 1 << 40
	default:
		return sizeValue{}, false
	}
	return sizeValue{raw: s, bytes: n * mult}, true
}

func invalidSizeMessage(field, value string) string {
	return fmt.Sprintf("%s quantity %q is invalid; use a positive size with an optional unit b/k/m/g/t (for example 512M or 2G)", field, value)
}

func validateEgressURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("egress url is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid egress URL: %v", err)
	}
	if u.Scheme != "file" {
		return fmt.Errorf("unsupported egress destination scheme %q; use file://<dir>", u.Scheme)
	}
	if u.Path == "" {
		return fmt.Errorf("file egress destination is empty; use file://<dir>")
	}
	return nil
}

func hasWhitespace(s string) bool {
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return true
		}
	}
	return false
}
