# Workflow builder page

## Purpose and route loading

React Flow represents tasks and dependency edges. The route determines the active saved workflow ID. Loading another workflow or task cancels superseded reads so a late response cannot overwrite the current route or selection. The plan endpoint supplies server-planned stages and node details. Builder (`ui/src/pages/WorkflowBuilderPage.tsx`)

## Editing and persistence

The builder maps edges into dependencies, exposes task and workflow timeouts and failure policies, and preserves zero or short timeouts on save. Its Advanced task tab accepts REST option JSON for conditional branches, joins, ordered iteration, context budgets and inline images. The builder uses POST for a new definition and PUT for a complete replacement. Run requires a saved definition without unsaved changes. [REST definition format](../api-reference.md) · Example options (`examples/branch_and_iteration.yaml`)

## Live updates and results

The builder subscribes to shared workflow events, caps visible logs and refreshes the active state on relevant events. Builder artifact requests use the workflow and selected task IDs to read its current projection. Execution History uses run identity to show historical artifacts. This prevents tasks with the same ID from sharing results across workflows or runs. Builder implementation (`ui/src/pages/WorkflowBuilderPage.tsx`) · Artifacts API (`internal/api/resources.go`)

## New tasks, editing defaults and dirty detection

On a newly added node the builder starts with three retries, a 30-second timeout, no approval, and blank provider/model fields. These are browser defaults for new canvas tasks. The backend also accepts an omitted timeout and zero retries on an API request. The builder converts saved record durations from nanoseconds to milliseconds when loading an existing graph.

A directed canvas edge from A to B serializes A into B's dependency list. The canvas checks self-links and cycles before connecting, and the server validates again at save and start. The Advanced tab must parse as an object for task options. Builder saves compare serialized payloads rather than relying on current node colors or plan status to decide whether the definition is dirty. On successful creation it navigates to the saved workflow ID. On replacement it records the new saved payload and reloads the execution plan.

[Create and execute paths](../execution-flows.md#create-edit-inspect-or-delete-a-workflow) · [Browser state](frontend-foundation.md#which-page-reads-which-state)
