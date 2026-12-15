# Core and DAG tests

- Workflow unit tests (`internal/core/workflow_test.go`) check readiness for a graph with independent branches and a join.
- Execution option tests (`internal/core/execution_options_test.go`) cover input path operations, image options and progress checkpoint compatibility.
- Artifact tests (`internal/core/artifact_test.go`) check run/workflow isolation and stable stage views. The benchmark compares indexed lookup against a full scan.
- Planner tests (`internal/dag/topo_test.go`) cover linear, parallel, mixed and empty plans. Validator tests (`internal/dag/validator_test.go`) cover missing dependencies, self-dependencies and cycles.
- Planner benchmarks (`internal/dag/topo_bench_test.go`) compare deep and wide graphs. Separate executor and DSL tests cover validation and runtime branch behavior. [Testing reference](../testing.md)
