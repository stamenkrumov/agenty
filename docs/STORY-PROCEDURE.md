# Story procedure — plan, design, breakdown, verification

**Standing framework procedure** (operator directive, LOCA-39, 2026-12-11):
story-type work follows this shape so it never has to be restated per task.
Applies to `Story`-type tasks and anything the operator flags as a larger,
multi-session story. Regular `Task`/`Bug` items keep the normal per-task loop.

## The procedure

1. **Plan first.** The adopting session writes (or extends) a plan document
   under `docs/` — problem, concept, components, and the outcome breakdown —
   and commits it on the story's task branch. The plan is the source the
   breakdown below is derived from.
2. **Design before implementation.** If the story involves UI/UX (screens,
   visuals, mockups, wireframes), the design is produced in **doop** before any
   implementation task starts, and the frames are named as the design reference
   in the plan and in the story's resolution comment. (Framework rule: design
   precedes implementation — see the project's AGENTS.md.)
3. **Break into outcome tasks.** One paca task per outcome item of the plan,
   created **in the current active sprint's Todo lane** (type `Task`, full
   description: where / what / impact / suggested fix + acceptance criteria,
   referencing the plan document's section). Create them in dependency order —
   task numbers ascend with pull order, so the watcher's normal selection
   (highest importance (priority), then oldest by date) implements them in the right order.
   Each outcome task carries its own dependency line.
4. **Final verification task, created last.** One verification task per story,
   in the same Todo lane with the highest task number (so it is pulled only
   after the outcomes). Its description must carry the lifecycle rule:
   *at its first verification run, if any outcome task is still open, the
   verification task posts the outstanding list once on itself and moves to
   **Blocked**; it is re-run once the outcomes land and may then reach Done.
   It is never marked Done while outcome tasks remain open.*
5. **The story itself is Done** when: plan + design are committed (and the
   story's branch is merged/deployed per the normal per-task flow), the outcome
   tasks exist in the Todo lane, the verification task exists, and the normal
   Done gate holds for the story task. The story's resolution comment links the
   plan document, the doop canvas and every created task number.

## Why

Larger stories kept arriving with the same instructions re-typed into each
task description (plan, design, breakdown, verification-with-Blocked-parking).
This procedure makes that the default shape of story work (LOCA-39).

## Worked example

LOCA-39 "Categorized pluggable tools" → plan `docs/PLAN-pluggable-tools.md`,
doop design frames, outcome tasks in the active sprint's Todo lane, final
verification task with the Blocked-parking rule.