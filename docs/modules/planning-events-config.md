# Planning, DSL, events and configuration

## DAG and DSL

`ValidateDefinition` checks names, IDs, graph structure, duplicate dependency IDs, allowed output schema types, failure policy and task bounds. The topological planner uses a sorted indegree frontier and emits deterministic stages. JSON/YAML compilation shares validation with REST definition admission. YAML task options use snake_case fields, while REST option JSON uses camelCase. DAG definition (`internal/dag/definition.go`) · Planner (`internal/dag/topo.go`) · DSL (`internal/dsl/dsl.go`)

## Events

The event package defines workflow, stage and task events and assigns IDs and timestamps when needed. Bounded dispatch can drop live deliveries. Buffered subscribers isolate slow sinks, delivery recovers subscriber panics, and shutdown drains queued dispatch. Execution transitions are persisted in the store before live fan-out where durable state changes occur. Bus (`internal/events/bus.go`) · Event types (`internal/events/types.go`) · Run transitions (`internal/store/runs.go`)

## Configuration

The configuration loader reads dotenv and supplies server/database defaults. Both production entry points share provider registration. The server handles authentication, origins, trigger keys and model pricing at startup. Config package (`internal/config`) · [Configuration reference](../configuration.md)
