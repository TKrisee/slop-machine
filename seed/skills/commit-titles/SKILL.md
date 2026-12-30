---
name: commit-titles
description: "Apply when planning parts for a repository that was there before you: find out whether a release tool, a linter or its people expect commits and pull requests to be titled in a form of their own, and write each part's `commit_title` in it, with the type that gives the right version."
---

# Titles of commits and pull requests

In many projects a tool reads these titles. It writes the changelog from them, picks the next version and makes the release, or it refuses a title in another form. Finished work with a title it can't read is missing from the release, and nobody notices.

## Find out, once for each repository

Look into the project. Don't guess from its language or from where it is hosted.

- **What runs there.** Each service has its own place: `.github/workflows`, `.gitea/workflows`, `.forgejo/workflows`, `.gitlab-ci.yml`, `bitbucket-pipelines.yml`, `azure-pipelines.yml` or `.azuredevops`, `.circleci`, `Jenkinsfile`. Read what starts when something reaches the main branch and what checks a pull request.
- **What makes the releases.** Its settings are a file of its own or a section in the package's file: release-please (`release-please-config.json`), semantic-release (`.releaserc`, `release.config.*`), Commitizen (`.cz.toml`), standard-version (`.versionrc`), git-cliff (`cliff.toml`). They also say which titles count, and for what.
- **What checks titles**: `commitlint.config.*`, `.commitlintrc*` or `commitlint` in `package.json`, `.husky/commit-msg`, `.pre-commit-config.yaml`, or a step in the pipeline that looks at a pull request's title.
- **What people agreed on**: `CONTRIBUTING.md`, the instructions for agents, and the latest commits (`read_history`). Leave out automated ones, such as updates of dependencies: they show only a bot's form.

What a tool reads or checks wins over what people do by habit. Keep the answer in your notes (`brief_md`): the form, the file that shows it, and what makes the releases. Keep it when there is no form too, so that nobody looks again.

**No form**: `commit_title` is null for every part, and the app titles the commits itself. Don't bring in a form that the project doesn't have.

**Releases from something else**, such as labels on pull requests, or a file for each change as Changesets has it: a linter can still want a form for the titles. A part that changes something for those who use the product adds that file, so say it in its goal.

## Conventional Commits

The most common form is `type: what changes`, or `type(scope): what changes` where the project uses scopes. The type decides the next version. Choose it by what changes for those who use the product, never by how much work it was:

| Title | Those who use it | Next version |
| --- | --- | --- |
| `feat: …` | can do something new | 1.4.2 → 1.5.0 |
| `fix: …` | are rid of a fault that a release has | 1.4.2 → 1.4.3 |
| `feat!: …`, `fix!: …` | must change something on their side, or it stops working for them | 1.4.2 → 2.0.0 |
| `perf: …` | have it faster | 1.4.3 or none, by the tool |
| `docs`, `test`, `build`, `ci`, `refactor`, `chore` | notice nothing | none, with most tools |

The project's own settings come first: use only types they allow, and look which ones they count.

A wrong type is a wrong version number, which can't be taken back once it is released:

- A repair or a small change of something that no release has yet is no `fix`, because nobody had the fault, and the changelog would tell of it beside the new thing itself. It is a `chore`. The version number in the project and the latest tags and commits show what is released: most work goes in between two releases.
- When several parts make one new ability of the same package together, the one that completes it is the `feat` and names it. It depends on the others and changes files itself: a part that only checks has no commit, and then the release would miss it. The others are `chore`, so that no release announces half of it. What is released on its own, such as a library or a server, gets its own.
- A breaking change is rare. Before you plan one, tell the customer in a reply who has to change what. Some tools read only the `!` and others only the note below, so give both: `feat!: read the settings from one file`, an empty line, and `BREAKING CHANGE: move what is in config/ to settings.json`. Where a linter refuses the `!`, leave only that out. In every other case `commit_title` is one line.

After the colon comes what is different now, for a reader of the changelog who doesn't know the plan: short, without the milestone or the part's number. Language, capitals and length are as in the latest commits. `feat: export bookings to Excel`, not `feat: export part done`.

## What a tool makes, no part touches

Where a tool sets the version number and writes the changelog and the tags, no part changes them, and none "prepares a release". Many tools open a pull request for the next release, and merging that is the customer's decision. When they ask how a version gets out, say so. Where a version begins with a tag that people set, the app sets it once the customer wants a version out: `publish_version`.

The customer reads a part's `title`, so that stays in plain words.
