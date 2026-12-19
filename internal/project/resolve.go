package project

import (
	"encoding/json"
	"fmt"

	"sandman/client"
)

// Validate runs semantic validation over an already-parsed Project without
// YAML path/line metadata.
func (p *Project) Validate() *Report {
	c := &collector{lines: map[string]int{}}
	validateSemantics(p, c)
	return c.report("", p)
}

// ClientPipelines resolves the project's declarative references (image
// names, input names, resource profiles, secret names) into concrete
// client.Pipeline specs. The project must validate first; otherwise an error
// wrapping ErrInvalid is returned.
func (p *Project) ClientPipelines() ([]client.Pipeline, error) {
	rep := p.Validate()
	if !rep.Valid {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, rep.Diagnostics[0].Message)
	}

	images := make(map[string]string, len(p.Images))
	for _, im := range p.Images {
		images[im.Name] = im.Ref
	}
	inputs := make(map[string]Input, len(p.Inputs))
	for _, in := range p.Inputs {
		inputs[in.Name] = in
	}
	resources := make(map[string]Resource, len(p.Resources))
	for _, r := range p.Resources {
		resources[r.Name] = r
	}

	out := make([]client.Pipeline, 0, len(p.Pipelines))
	for _, pl := range p.Pipelines {
		tr := &client.Transform{
			Image:              images[pl.Image],
			Cmd:                cloneStrings(pl.Cmd),
			Stdin:              cloneStrings(pl.Stdin),
			ErrCmd:             cloneStrings(pl.ErrCmd),
			ErrStdin:           cloneStrings(pl.ErrStdin),
			Env:                cloneStringMap(pl.Env),
			User:               pl.User,
			Workdir:            pl.Workdir,
			AcceptReturnCode:   pl.AcceptReturnCode,
			DatumTries:         pl.DatumTries,
			DatumTimeout:       pl.DatumTimeout,
			JobTimeout:         pl.JobTimeout,
			QueueTimeout:       pl.QueueTimeout,
			PlacementTimeout:   pl.PlacementTimeout,
			PreparationTimeout: pl.PreparationTimeout,
			EvaluationTimeout:  pl.EvaluationTimeout,
			PublicationTimeout: pl.PublicationTimeout,
			TotalTimeout:       pl.TotalTimeout,
			PodSpec:            pl.PodSpec,
			PodPatch:           pl.PodPatch,
		}
		if len(pl.Secrets) > 0 {
			tr.Secrets = make([]client.SecretMount, len(pl.Secrets))
			for i, s := range pl.Secrets {
				tr.Secrets[i] = client.SecretMount{
					Name:      s.Name,
					Key:       s.Key,
					MountPath: s.MountPath,
					EnvVar:    s.EnvVar,
				}
			}
		}
		if pl.Resources != "" {
			r := resources[pl.Resources]
			if r.Requests != nil {
				req := &client.ResourceRequests{}
				if r.Requests.CPU != nil {
					req.CPU = *r.Requests.CPU
				}
				if r.Requests.Memory != nil {
					req.Memory = *r.Requests.Memory
				}
				if r.Requests.Disk != nil {
					req.Disk = *r.Requests.Disk
				}
				if r.Requests.GPU != nil {
					req.GPU = *r.Requests.GPU
				}
				tr.ResourceRequests = req
			}
			if r.Limits != nil {
				lim := &client.ResourceLimits{}
				if r.Limits.CPU != nil {
					lim.CPU = *r.Limits.CPU
				}
				if r.Limits.Memory != nil {
					lim.Memory = *r.Limits.Memory
				}
				tr.ResourceLimits = lim
			}
		}

		cp := client.Pipeline{
			Name:         pl.Name,
			Description:  pl.Description,
			Transform:    tr,
			MaxQueueSize: pl.MaxQueueSize,
			Autoscaling:  pl.Autoscaling,
			Standby:      pl.Standby,
			OutputBranch: pl.OutputBranch,
			Reprocess:    pl.Reprocess,
			EnableStats:  pl.EnableStats,
			Placement:    pl.Placement,
		}
		if pl.Input != "" {
			in := toClientInput(inputs[pl.Input])
			cp.Input = &in
		}
		if pl.Parallelism != nil {
			cp.Parallelism = &client.Parallelism{
				Constant:    pl.Parallelism.Constant,
				Coefficient: pl.Parallelism.Coefficient,
			}
		}
		if pl.ChunkSpec != nil {
			cp.ChunkSpec = &client.ChunkSpec{
				Number:    pl.ChunkSpec.Number,
				SizeBytes: pl.ChunkSpec.SizeBytes,
			}
		}
		if pl.Spout != nil {
			cp.Spout = &client.Spout{Overwrite: pl.Spout.Overwrite, Marker: pl.Spout.Marker}
		}
		if pl.Service != nil {
			cp.Service = &client.Service{
				InternalPort: pl.Service.InternalPort,
				ExternalPort: pl.Service.ExternalPort,
				Annotations:  cloneStringMap(pl.Service.Annotations),
			}
		}
		if pl.Egress != nil {
			cp.Egress = &client.Egress{URL: pl.Egress.URL}
		}
		if pl.Requires != nil {
			cp.Requires = &client.ContextRequires{
				Pack:    pl.Requires.Pack,
				Path:    pl.Requires.Path,
				Subject: pl.Requires.Subject,
			}
		}
		if pl.Quality != nil {
			raw, err := json.Marshal(pl.Quality)
			if err != nil {
				return nil, fmt.Errorf("pipeline %q quality: %w", pl.Name, err)
			}
			cp.Quality = raw
		}
		out = append(out, cp)
	}
	return out, nil
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
