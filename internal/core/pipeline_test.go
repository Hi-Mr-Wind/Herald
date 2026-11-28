package core

import (
	"encoding/json"
	"testing"
)

func TestPipelineSpec_解码兼容包裹与裸spec(t *testing.T) {
	wrapped := []byte(`{
	  "apiVersion": "herald/v1alpha1",
	  "kind": "Pipeline",
	  "metadata": {"id": "r-1"},
	  "spec": {
	    "trigger": {"type": "api"},
	    "nodes": [
	      {"id": "c1", "type": "condition", "with": {"expr": "true"}},
	      {"id": "s1", "type": "send", "with": {"channel": "ch"}},
	      {"id": "s2", "type": "send", "with": {"channel": "ch"}}
	    ],
	    "edges": [{"from": "c1", "to": "s1", "when": "true"}]
	  }
	}`)
	var spec PipelineSpec
	if err := json.Unmarshal(wrapped, &spec); err != nil {
		t.Fatalf("解包裹文档: %v", err)
	}
	if len(spec.Nodes) != 3 || spec.Trigger.Type != "api" {
		t.Fatalf("包裹文档解出空 spec? nodes=%d trigger=%q", len(spec.Nodes), spec.Trigger.Type)
	}

	bare := []byte(`{
	  "trigger": {"type": "api"},
	  "nodes": [{"id": "s1", "type": "send", "with": {"channel": "ch"}}],
	  "edges": []
	}`)
	var spec2 PipelineSpec
	if err := json.Unmarshal(bare, &spec2); err != nil {
		t.Fatalf("解裸 spec: %v", err)
	}
	if len(spec2.Nodes) != 1 {
		t.Fatalf("裸 spec 解码错误: nodes=%d", len(spec2.Nodes))
	}
}
