---
name: milestones
description: "Apply when splitting a request into MVP milestones, planning the next milestone's parts or placing a new wish. Many small milestones of about the same size, each with an exact end that the operator can check; M1 runs early and shows the core loop."
---

# Milestones

- **One milestone for a small, fully specified deliverable.** If the complete runnable result fits in roughly five parts or fewer, cover all stated behavior and edge cases in one milestone. Use independent parts where useful.
- **For larger or open-ended work, show the core loop early.** M1 is the earliest presentable increment the operator can try. Follow it with runnable vertical increments, as many as the work needs. Keep later requirements in the roadmap.
- **Small and even.** A milestone is planned with 5 to 10 parts, 15 at most. Only repairs may take it over that later. When one gets larger, find the point in it where the operator could already use something, and make two of it. Ten small milestones are better than three large ones: the operator sees something new often, and says early what should be different.
- **An exact end.** Each milestone's `goal` says when it's done, so that the operator, the parts and the review all go by the same: what the operator can then do or see, how often, how fast, on what. Turn a vague wish into something one can check. "Search works well" becomes "Three letters of a recipe's name show the recipes that match within half a second, with 500 recipes in the list, and a word that matches none says so". When the number is your own, say so to the operator.
- **Every milestone ends with the project itself.** Its result is the working product with everything that is finished by then, never evidence of it, such as a recording, pictures, measurements or a report. `try_it` says exactly how to try it: the command, the URL, what to click, what they should see. When the operator gets it as a packed program, a part of every milestone that changes it packs it again, also for the main computer when it can run there, because that is where they open it.
- **Vertical slices, not layers.** "Add a recipe and see it in the list" beats "database layer", then "API", then "UI".
- **Risky unknowns go early.** If the whole idea depends on something uncertain (a file format, an API's limits, offline behaviour), prove it in M1 or M2.
- **Explicit stages take priority.** Honor the operator’s stages and milestone count when specified.

## Where a new wish goes
- Into the milestone whose `goal` it belongs to. When it fits none, it gets one of its own, placed by how much the operator cares about it.
- Into the current one only when its `goal` can't be met without it, or when the operator wants it now. A milestone that keeps taking in wishes never ends, and the operator gets nothing.
- Say in a sentence which milestone brings it.

## Parts inside a milestone
- Parts run in parallel in separate worktrees, so make them independent: different files or modules wherever possible. Use `depends_on` only when a part truly needs another's merged code.
- When parts would edit the same registry, route table or configuration, give each part a separate file and assign one part to wire them together.
- Each part has one goal, its requirement ids and a check that can fail (see `check-commands`).
- Every requirement of the milestone you plan is covered by at least one part. Of the next one, only what can begin now needs parts.
- Give a part `narrow: true` only when it's a small edit that its check proves: a small model does it and no Reviewer tries it.
- Name at most 3 skills per part, from the library.

## Don't
- Don't plan a milestone whose only result is internal ("set up the project", "refactor") or is only evidence, such as a recording or measurements of what is there already.
- Don't ask the operator technical questions (stack, libraries, storage). Choose a sensible default and record it as an assumption.
