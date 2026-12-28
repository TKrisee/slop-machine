# Skills

Skills are short instructions agents follow when a part needs them. The library starts with the pstack skills and the house skills. Open it from **Settings** > **Skills**, and click a skill to read its files.

- **Upload** a skill as a zip, a folder or a single `SKILL.md`. A skill with the same name is replaced.
- **Scan this computer** finds skills in `~/.agents/skills`, `~/.codex/skills`, `~/.claude/skills` and plugin folders, and copies the ones you pick.
- **Archive** hides a skill from agents. **Restore** brings it back.

Agents learn, and what they learn is there for every project:

- **From you.** Give the lead a tip, such as how a program should be started. When it holds for other projects too, the lead keeps it as a skill at once, and the chat says so in a sentence. If you don't want it, say so in the chat.
- **From the work.** When an agent finds a way of working that works and other projects can use, the lead keeps it. After each milestone it also looks at what went wrong, what went well and what the workers found out. Most of the time there is nothing to keep, and it says nothing.
- **Clean-up.** The lead puts skills on the same subject together. A learned skill that no work has used for 30 days goes to the archive, where you can restore it. Built-in skills and your own are never archived by themselves. **Settings** > **Skills** shows how often agents were given each skill.
- **When you ask.** `/learn` with a link, an attached file or a folder's path makes a skill from it. `/learn what we just did` makes one from the project. Asking the lead in your own words to learn something does the same, and then an agent can also try it first: the lead keeps it once it works. When nothing is worth keeping, it says so.

An agent that names an unknown skill goes on without it, and the chat notes it.
