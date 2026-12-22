package dag

import (
	"fmt"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

func BenchmarkBuildExecutionPlan(b *testing.B) {
	for _, shape := range []string{"deep", "wide"} {
		b.Run(shape, func(b *testing.B) {
			const count = 2000
			wf := core.NewWorkflow("benchmark", "Benchmark", "")
			previous := ""
			for i := range count {
				id := fmt.Sprintf("task-%04d", i)
				var dependencies []string
				if shape == "deep" && previous != "" {
					dependencies = []string{previous}
				}
				if err := wf.AddTask(core.NewTask(id, wf.ID, id, "", nil, dependencies)); err != nil {
					b.Fatal(err)
				}
				previous = id
			}
			planner := NewTopologicalPlanner()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := planner.BuildExecutionPlan(wf); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
