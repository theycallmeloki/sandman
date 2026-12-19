package cli

import "testing"

func TestPipelineBuilderTimeoutFlags(t *testing.T) {
	oldImage, oldCmd, oldInput := pipelineImage, pipelineCmd, pipelineInput
	oldQueue, oldPlacement, oldPrep := pipelineQueueTimeout, pipelinePlacementTimeout, pipelinePreparationTimeout
	oldEval, oldPub, oldTotal := pipelineEvaluationTimeout, pipelinePublicationTimeout, pipelineTotalTimeout
	defer func() {
		pipelineImage, pipelineCmd, pipelineInput = oldImage, oldCmd, oldInput
		pipelineQueueTimeout, pipelinePlacementTimeout, pipelinePreparationTimeout = oldQueue, oldPlacement, oldPrep
		pipelineEvaluationTimeout, pipelinePublicationTimeout, pipelineTotalTimeout = oldEval, oldPub, oldTotal
	}()
	pipelineImage = "alpine:3.21"
	pipelineCmd = "true"
	pipelineInput = "in@master"
	pipelineQueueTimeout = "1m"
	pipelinePlacementTimeout = "2m"
	pipelinePreparationTimeout = "3m"
	pipelineEvaluationTimeout = "4m"
	pipelinePublicationTimeout = "5m"
	pipelineTotalTimeout = "10m"
	p, err := buildPipelineFromFlags("timeout-flags")
	if err != nil {
		t.Fatalf("buildPipelineFromFlags: %v", err)
	}
	tr := p.Transform
	if tr == nil || tr.QueueTimeout != "1m" || tr.PlacementTimeout != "2m" ||
		tr.PreparationTimeout != "3m" || tr.EvaluationTimeout != "4m" ||
		tr.PublicationTimeout != "5m" || tr.TotalTimeout != "10m" {
		t.Fatalf("timeout flags transform = %+v", tr)
	}
}
