# Checks and delivery

## Checks and proof

Every part has one check command. The worker runs exactly that check after its last edit, and its passing run is the proof. When one last part builds on all the others, its check stands for the whole milestone. When your branch moved meanwhile, the check runs again on what you get. In a project that goes online, commits of your own that aren't online yet join afterwards without another run, and the delivery then says that the check didn't run on all of it together. The lead then reviews the commits. Every milestone gets a lead review.

A check runs in the worker's own copy on exactly what the worker submitted, which Slop Machine commits there first. Whatever the check changes is undone afterwards, except in folders Git ignores, so build caches carry over to the next run. For a milestone with several parts, the lead can add an integration part that depends on all the others. It starts once they are combined, so its check runs on the combined code, and it needn't change a file. Without such a part, the delivery says "merged check skipped". Check cards show the command, its exit code and the end of its output.

Checks have network access. They run with a private home folder unless the project's access level is High or Full. Each run gets its own temporary folder, removed when it ends. Workers install the packages the project needs themselves, inside their copy. They and the checks share the project's package caches (Go, npm and pip), so nothing is downloaded twice. The project's caches go when its last copy does. In Codex's sandbox a check can read your computer except your home folder, apart from the toolchains your `PATH` runs from there, and writes only to its copy and its own folders. On Windows it runs within the limits of [commands outside the sandbox](safety.md#commands-outside-the-sandbox) instead, so there it can read your home folder.

The worker runs its own check and fixes what fails within its turn, as you would by hand. When a part still fails its check, stalls or needs an answer, the lead decides at once how it goes on, and asks you if only you can say. The same goes for a part of the next milestone, but such a part never pauses the project. The other parts run on meanwhile. When three fail in a row and nothing gets finished in between, the project pauses, and the chat says why. So it does when the same part stops for the third time and you haven't written anything in between: the agents can't solve it alone then. A worker that only waits, for another one or for the lead, doesn't pause anything while others work: it goes on when it gets a message or the work it waits for is finished. It also pauses when the finished parts still don't work together after two repairs. Choose **Resume** when you're ready: the count starts again.

## Your uncommitted files

Agents work from commits only. Before each milestone the lead looks at the files you haven't committed:

- Real work the milestone needs is committed for you, with your own Git, so your hooks run.
- Leftovers from your editor or tools are left alone.
- When the lead isn't sure, the chat asks once and lists the files, each with what changed (changed, new, deleted and so on): **Commit them**, **Put them aside** (Git's stash), **Throw them away** (names any new files it would delete: "This can't be undone.") or **Leave them**. The app runs exactly that Git command. It throws nothing away when a file changed after it asked, and looks again. **Leave them** waits until those files change.
- If a merge or rebase is unfinished in your folder, finish or cancel it first. The chat says so.

## Delivery

When a milestone passes its checks and the lead's review, Slop Machine brings it into the branch you have checked out with a plain Git fast-forward:

- Uncommitted files stay as long as Git doesn't have to overwrite them.
- If finished work has to go into a folder that is protected against changes, a card names it and asks. **Allow** turns the protection off for a moment, puts the work there and turns it on again. **Deny** leaves the folder as it is, and the lead looks for another way.
- If Git refuses because of your uncommitted files, the lead judges exactly those files, as above. It commits real work and re-applies the milestone on top. It stashes leftovers and brings them back right after. When it isn't sure, it asks the same question. If your stashed files clash with the milestone, Git keeps them in its stash and the chat names the stash.
- Any other refusal from Git goes to the lead as failed work, with Git's message. There is no "try again" card.
- If your branch moved meanwhile, Slop Machine puts the milestone on its newest commit right before the delivery and runs the check once more. In a project with several folders, a folder the milestone didn't change is checked as you have it now. If the work no longer fits, it goes to the lead like any failed work, and the milestone starts over on your new branch.
- With several folders, each changed folder gets its own commits. Git first tries the delivery in every folder, and only then do the folders change. If one still can't take its commit after others have, the project pauses with Git's message and **Resume** finishes the rest.

The delivery card shows the commit, how to run the result and what to try.

Submodules:

- Initialize each submodule at the commit the main repository records.
- Agents can read a submodule on a detached HEAD. To let them change it, check out a branch in it.
- Nested submodules are not supported.
- A delivery commits each changed submodule on its branch first, then the main repository with the new submodule versions.

Git LFS:

- Before a delivery writes anything, Slop Machine runs `git lfs fsck` to check that every large file is on your computer. If one is missing, the lead gets Git LFS's message as failed work.
- Git LFS's own pre-push hook uploads large files when finished work is pushed.
- Agents can't change `.lfsconfig`. A worker's change to it isn't committed.

Disk space: each worker gets its own copy, a `git worktree` of your repository with no branch checked out, so you can switch to any of your branches meanwhile. `git worktree list` shows the copies while they are in use. Only Slop Machine runs Git: agents never run `git` or `gh`, and their commands can read your repository's Git data but not change it, so they can't move your branches, tags or stash. The folders of a project with several folders lie side by side in the copy, as on your disk, so relative paths between them work. A worker gets only the submodules its part needs. Git LFS files come from your repository's own large-file store, never downloaded again, and the checked-out ones are copy-on-write clones of it where the disk supports it (`git lfs dedup`), so a copy's large files take almost no extra space. Copied ignored folders use copy-on-write where the disk supports it, as APFS does. Otherwise the chat says once how much space each worker's copy of that folder uses.

## Packed games, installers and other files

What you get as a file and not as source, such as a packed game, an installer or a film, comes whole into the folder `Finished` in your project folder, as soon as its task is finished. Each task gets a folder of its own there, named by the time and the task. The message in the chat has a button that opens it. A program is ready to start there, and once the milestone is delivered, a button starts it: see [Opening the app](#opening-the-app). To pass it on, ask for an archive.

Git ignores `Finished`, so nothing in it is committed or uploaded. It has only the newest: once a milestone that made such files is delivered, Slop Machine deletes the folders of earlier ones there by itself. To keep a version, copy its folder out of `Finished`. An earlier folder stays for as long as **Open project** opens something in it or a task still works with it, and a milestone that made no such files deletes nothing. Files and folders of your own there are left alone.

## Branches, pushing and pull requests

Pushing is off by default. Turn on **Settings** > **General** > **Upload finished work** for every project, or set a project to **Default**, **Allowed** or **Not allowed** in its settings.

When pushing is allowed and your checked-out branch follows a branch on a remote (its upstream, such as `main` on GitHub or GitLab), your upstream gets each task as soon as it is finished, and your project folder gets the whole milestone:

- **A task is finished.** It has passed its check and the Reviewer has tried it. Slop Machine puts it into your upstream at once, with Git alone, so any host works. On GitHub it can do that [through pull requests](#pull-requests-on-github). Your upstream can hold half of a milestone. When something still keeps finished tasks from getting there at the end of a milestone, the milestone is delivered all the same, and the next one's tasks go there together with them. The delivery in the chat says why until they are in.
- **A milestone is finished.** The lead has reviewed all of it together. The same commits then go into your project folder, joined with commits you made there yourself.
- **In between.** When finished tasks, or changes others made online, aren't in your folder yet, **Now** in the project's sidebar says how many, and **Update my folder** brings them in. Files that you changed and didn't save in Git are listed first and put aside for the update only when you say so. They come back after it. When a program has the project open, such as an editor, it is named first too, so that you can save your work there. A finished milestone doesn't wait for that: its message names the program and says what to do when it asks about changed files. Slop Machine only sees programs that keep a file of the project open, as most big editors do, and none on Windows.
- **Others change the upstream.** Their commits join the agents' work, and an agent brings conflicts together. The lead is told and looks at what it means for the plan.

When a release tool such as release-please or semantic-release reads the titles of your commits or pull requests, or a linter checks them, the lead looks for that in your repository's workflows, settings and latest commits, and titles the work in that form: `feat: export bookings to Excel`. The version number, the changelog and the release stay with that tool. In a repository without such a form, tasks are titled as in the chat.

The lead knows what is merged and what your folder has, also when you merge or pull yourself, because Slop Machine asks Git each time. Every merge, failed merge and update of your folder is in the project's chat. The **Details** of a merge say what changed in each task and what the Reviewer tried. When something fails, the chat says why once (a lost connection only when the next try fails too), and Slop Machine tries again when you come back to its page, and every ten minutes.

- Pushing uses plain `git push` and your own Git setup. Slop Machine pushes only to your upstream and to its own branches, only forward, and never overwrites or deletes a branch. The first milestone starts from the remote version of your branch, so your unpushed local commits stay out unless you chose **Commit them**. When you allow pushing later, after a milestone was delivered on your computer only, what that work was built on goes online with it, your own commits included.
- Every folder of the project, and every changed submodule, needs a branch with an upstream. A submodule goes before the project that uses it.
- Slop Machine doesn't wait for tests that run on the host, such as a GitLab pipeline. Only pull requests on GitHub wait for them.
- When you may not push to your upstream, such as to a protected `main`, finished tasks wait on the host on Slop Machine's own branch, `slop-machine/milestone-1-1a2b3c`. The chat says so once. Merge that branch there, or allow your account to push to your upstream: Slop Machine tries it again every ten minutes.

With pushing off, or no upstream, every milestone is delivered into your project folder only, as one commit. In a repository with a form for titles it is one for each task that changed files, unless you sign your commits or committed something yourself meanwhile: then it is one with all their titles.

### Pull requests on GitHub

Sign in to GitHub under **Settings** > **MCP servers**, and a project on GitHub gets a pull request for each finished task. Slop Machine waits for GitHub's checks and merges it once they pass. Tasks that finish meanwhile go into the next pull request together. One that isn't merged at the end of its milestone takes in the next one's tasks too.

- When a check fails, or GitHub refuses the merge, the lead gets the reviews, comments and check results. It plans a fix, or says in the chat why the work waits and what you can do.
- What others add to the pull request's branch joins the work, such as the commit of a GitHub job that formats the code. Slop Machine then uploads the work once more, because GitHub runs no checks for such a commit.
- It needs the [Slop Machine MCP GitHub App](https://github.com/apps/slop-machine-mcp). Install it for the repository with **Choose repos**. It needs read and write access to **Contents** and **Pull requests**, and read access to **Checks** and **Commit statuses**.
- Without the sign-in, or in a repository that you didn't choose, finished tasks go into your upstream with Git alone, as on any other host, and don't wait for GitHub's checks. The chat says so once.

## Publishing a version

When others should get what is finished, say "publish it" in the project's chat. The lead looks which versions are online, picks the next name and writes in a few lines what is new. A card shows you both, with **Publish** and **Not now**. Agents can't publish anything themselves, and nothing goes out before you press **Publish**.

Slop Machine then puts the version's Git tag, such as `v1.2.0`, with those lines on the finished work in your main branch online. It pushes nothing else, with your own Git setup, so it works with any Git host. What is merged after the card came goes into the next version. When your repository has a release process that starts with a new tag, such as a GitHub Actions or GitLab pipeline that packs the downloads, it runs by itself. When it has none, or one that somebody has to start by hand, and people should get a download, the lead has that changed first. A download can also go out for a trial before everybody gets it, as a version such as `v1.2.0-rc.1`.

On GitHub, when you are signed in for [pull requests](#pull-requests-on-github), Slop Machine watches what runs for the version, and the chat says how it went, with a link. When something fails, the lead looks at why and plans the repair, which goes out as the next version. With another host the chat says that the version is online, and you see the rest there.

Publishing needs **Upload finished work**, and all finished work has to be in your main branch online first. Where it [waits for you to merge it](#branches-pushing-and-pull-requests), do that and write to the lead. A version that is out is never replaced.

## Opening the app

When a milestone is delivered, the lead says how to open the result: a file to open, a finished one from the folder `Finished`, such as a packed game, or a command that starts the app and the local address it serves. **Open project** or **Run project** in the project header (or `/open`) opens the file, as a double click would, or runs the command in the project folder with your environment plus `HOST` and `PORT`. The header button and **Open the app** on the delivery card show the exact command first, such as "Runs: npm start"; when the header has no room for all of it, hover to read the rest. The app opens the address once it answers, waiting up to two minutes. **Stop app** stops it, and is there for as long as it runs, also when a later milestone has nothing to open. A program with a window of its own, such as a game, just opens; close its window when you're done. For a finished file the header button has its name, such as **Open Tower.app**. When that is a program for another system, such as a Windows game on a Mac, the button is **Open the folder**, for the folder it is in. Only the newest delivery card offers **Open the app**.
