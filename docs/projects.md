# Projects and the chat

## The app at a glance

The sidebar has the **Shop**, the **Inbox**, your projects, and **Search everything** (⌘K or Ctrl+K). In a narrow window it shows only the pictures.

- The **Shop** is where you ask for new work. Its right side shows each provider's remaining usage.
- The **Inbox** shows a number for what is new and for every question you haven't answered yet. **Needs you** (open questions) comes first, then what is new, then everything else by day, with what you answered. Search it by words from a question or an answer, or pick a project or a kind. Press an entry to see it with its pictures on the right and to answer it there, and **Open in chat** to see it where it was written. When an agent needs your word, such as an OK on a picture, its message has buttons and stays under **Needs you** until you press one, react with an emoji or reply.
- Each project has a chat with a status dot and unread and mention counts.
- A message's number in a text, such as #12, takes you to that message. Search finds it by its number too. It covers messages, cards, file names and commits, in all projects or in one. Write what you remember, in any order. What you wrote word for word comes first, the newest at the top, and then the best of the others, also with only some of the words. “Vault” finds “vaulting” too (for English words). “Video”, “picture” or “sound” finds messages with such a file. The agents search the chat the same way.

## The Shop

Tell the Shop what you want in your own words. You don't need paths or special phrases. The Shop finds out where your message goes:

- **Something new.** It opens a project with its own chat, in a new folder in your projects folder. The default projects folder is `~/Slop Machine Projects`; change it in **Settings** > **General**.
- **Work in a project you already have.** It passes your message to that project's lead.
- **A folder Slop Machine doesn't know yet.** Write its path, and the Shop opens a project there. The folder can be anywhere in a Git repository; the project uses the repository's top folder.
- **A change to something that exists, but it isn't clear which.** It asks which project or folder you mean. Pick a project, use **Choose folder**, or answer in your own words ("the game one").
- **A picture only.** It makes the image and posts it (see [Images](#images)).
- **A question.** It answers in the Shop, and no project is made.

One message can be about several projects, such as "set up a project for these three folders and another for those four". Each project gets only what is about it, and the files you attach go to all of them.

Your folder doesn't need to be committed first. See [Your uncommitted files](delivery.md#your-uncommitted-files).

## Starting a project

Every project starts with one card, and nothing is built before you say yes to it. The card says:

- what the lead understood, with the problem behind it;
- what is already there, for a project you had before. The lead reads through it first, without changing anything;
- what it would add;
- when it's done: what you can check yourself at the end, and what you might expect but won't get. A wish such as "faster" is a number there;
- what you'll get first, and what it assumes;
- which missing programs the app installs when you press **Start** (see [Missing programs](settings.md#missing-programs));
- where the project goes. **Change** puts a new project in another new folder.

If something is wrong, or the goal should be another one, write it in the project's chat. You get a new card, and the old one says it was replaced. The first plan is made with the card, so work begins as soon as you press **Start** or tell the lead to go ahead. After that, new requests in the project need no OK: the lead says what it understood and when it's done, and carries on.

If you only want a project set up, there is no card: the lead says that it is ready, and it waits as **Ready** until you write what you want. Work that only tries something, such as whether a program starts, ends with the result and adds nothing to your project.

When your request could mean different things and the lead isn't sure, it asks first: two or three meanings, each with how to tell it apart. Pick one, or say it in your own words. What you press on a card shows on that card, not as a message of yours. During a project, only the work that depends on your answer waits.

For a project you had before, a **Tester** starts its local version in a copy of its own meanwhile and uses it the way a customer would. It is told to look and click only, and never to delete, pay for or send anything. It tells the lead in the chat what is broken or confusing, and the lead puts what matters on the card, or on a new one when the first is already there. Nothing waits for the Tester. It has 20 minutes and then finishes up, and what it started and its copy go when it ends. When there is nothing to start or it can't, it says so. When it needed a program the sandbox refuses, such as Unity, it tries again once you have allowed that for the project. To let it see the pages of a website, see [A browser for the agents](mcp-servers.md#a-browser-for-the-agents).

## Projects and several folders

The dot beside a project is teal while it runs, green when it is done, amber when it is paused or waiting, and red when it is blocked. After **Pause** it says "Pausing..." until the last worker has finished, and then "Paused".

The project header shows the current milestone, **Open milestone result**, **Pause**, **Stop** or **Resume**, **Pins**, **Settings** and **Search**. From **Pause** on they are icons, with the label on hover. **Pins** lists the pinned messages whole, newest first, with their pictures, videos and cards. Point at one to jump to it in the chat, however far back it is, or to unpin it. The right panel has four tabs:

- **Now**: the status, when the current milestone is done and how far it is, the questions that wait for you, and everyone at work, with what they are doing, for how many minutes, and on which model. Who works on the next milestone already says so. A part that waits for something, such as a computer that can’t be reached now, says what for. Point at a row to read all of it. Click a question to go to it, or a part to open its thread.
- **Plan**: the milestones, each with a short name. Open one to see what it delivers, when it's done, and its parts: stopped, in progress, up next, done and dropped, with the worker, the folder in a multi-folder project and, until the part is done, the latest note; its model shows on hover.
- **Rules**: what you decided for all work on the project. The Lead writes down the rules you tell it in the chat, and you can add, change or remove one here. Every agent gets them with its work, and the ones at work hear of a change at once. Agents also follow what your project itself tells whoever works on it, in files such as `AGENTS.md` or `CLAUDE.md`, but what you say counts more.
- **Files**: every file attached in the project, newest first. Pictures and other files have pages of their own. In an open picture, the arrows go on through all of them, from page to page.

Each part has its own thread with its requirements, check, skills, agent and copy.

A project can span several Git repositories. Add or remove folders in the project settings, while no milestone is running. One repository belongs to one project at a time. Each part of a plan says which folder it changes, and its line in the **Plan** tab names that folder.

## Milestones

The lead splits the work into small milestones, smallest useful version first, and runs them one after another without waiting for you. A milestone usually has 5 to 10 parts and never more than 15, so you get something new to try often. Only what repairs a milestone can take it over that.

Each milestone says under **It's done when** what you can do or see then. The lead reviews the milestone against exactly that. You find it in **Now** and in **Plan**.

What you wish for on the way goes into the milestone it fits, and the lead tells you which one that is. It goes into the current one only when that one can't be done without it, or when you say that you want it now.

**The next milestone can begin early.** When a worker has been free for five minutes, the lead plans what can already start of the next milestone, but nothing beyond that. Work on the current milestone always comes first: when no worker is free for it, one of the next milestone stops and goes on later. **Now** shows which workers are ahead. As soon as everything of the current milestone is done, those workers write down where they are and stop, after 3 minutes at the latest. The lead then reviews and delivers the milestone, and they go on where they stopped. Nothing of the next milestone is in what you get: what is ready already waits, and is tested again and added when its own milestone has begun. When a worker can't go on, the lead looks at it at once, as for the current milestone, but the project never pauses for it: when it stops for the third time, it tries again after another part is finished.

Plan cards show the parts and their states. When this milestone's parts change, a card shows which are new, dropped or go on. What changes in a later milestone, the lead tells you.

## Lead, workers and the chat

The lead plans, reviews every milestone and answers you. It can look in the project's folders at any time, but not change them. Workers build one part each, each in its own copy of the project. Up to **Worker limit** workers (default 4) run at the same time across all projects. Each project can have a limit of its own, in its [settings](settings.md#access-cards-and-project-settings). Those limits together never exceed the one for all, and projects without their own share what is left. Their short commands start at once. Long ones, such as builds and full tests, take turns when the computer is busy, and the line under the chat says so.

The lead picks the model and effort for each part within the project's cost profile. The panel on the right shows them for every agent. Small edits, such as another text or colour, use the small-edit model at low effort. A part can also name up to three skills, an MCP server it needs, and ignored folders to copy into the worker's copy, such as build caches. Project settings show those folders under "Worker copies start with".

When a worker has finished a part, the **Reviewer** tries it out in the worker's copy before it counts as done. It is a model of the other provider when that one can work now, otherwise another model of the same provider, otherwise the same model in a session of its own. If the project has a design, such as a mock-up, a style guide or a drawing, the worker shows you its result beside it, and the Reviewer compares the two as well. You see what it finds in the chat, in plain words, and the worker fixes it and answers there. Then the Reviewer looks once more, and the lead decides about anything still open when it reviews the milestone. A Reviewer that finds nothing writes nothing: what it tried stands under the finished task in **Plan**. One that can't work holds nothing up, and the chat says so. When you stop the project during a review, **Resume** starts with that review. The lead leaves it out for a small request, where the automatic check is enough.

### The project chat

Everyone writes in one chat, and you see all of it. "Worker 1 → Worker 2" shows who a message is for.

- Write without a tag and the lead answers right away, also while the workers build and, when it runs on Claude, while it works on a big plan. It changes the work only when your message calls for it. A small correction reaches the workers it concerns at once. When you change direction, only the work that no longer fits stops, and the new work starts beside the rest. Each message gets its own answer, and several about the same thing share one.
- Type `@` and pick an agent, anywhere in your message, and it goes to that agent and not to the lead. Tag several, such as "tell @Worker 4 and @Worker 12 to stop using red", and each of them gets it and answers. To the lead it then goes only when you tag it too. A reply to an agent's message goes to it too, as long as **@ ON** stands beside the message box: press it, and the lead gets the reply. Your answer to a worker's open question goes to that worker, so there is no switch beside it. The agent gets your message in the middle of its work, usually within seconds, and answers in the chat. Its check, or a long command that it runs outside the sandbox, goes on meanwhile. An agent that hasn't started gets it when it starts, and one whose part the Reviewer is trying, once that is done.
- Sometimes the lead answers in place of the agent you write to: when that agent has finished, when it can't go on because the work is paused or stopped or waits for you, and for the Reviewer and the Tester, which don't read messages. The line above the message box says so before you send, and a line under your message, or under the card you pressed, says why and stays there, such as "Worker 3 has finished, so the Lead answers". For several such agents the lead answers once. It also answers when an agent has your message and stops working without an answer, although it was told twice.
- The lead can also ask the lead of another project of yours: tell it to, such as "ask #sign-maker how wide the sign is". Type `#` and pick the project, or write its name. The first time, a card asks whether the two projects may talk to each other. You see all of it in both chats, with the other project's name. When one needs something changed in the other project, the two leads settle that themselves, and the lead there plans the work. If you don't want it, say so in either chat. A card with **Yes** and **No** asks you only when it changes what you asked for or decided, costs money or can't be undone. A stopped or paused project answers, but takes up what it was asked for only once its work goes on. A task that needs something from the other project waits until the lead there writes, and the rest goes on. When nothing else is left, the project says **Waiting for** and the other project's name, and the chat tells you if that one is paused: then press **Resume** there, not here. The lead looks whether it can move that task to a later milestone, so that what is finished reaches you without it. You can connect projects and end a connection in the [project's settings](settings.md#access-cards-and-project-settings).
- Ask whether something could be made, such as "could the shop take orders by phone too?". The lead answers and gives you a card with **Build it** and **Not now**. Nothing of it is built before you choose, and other work goes on meanwhile.
- Say "publish it" when others should get what is finished. A card asks you first: see [Publishing a version](delivery.md#publishing-a-version).
- Agents sometimes build a tool for their own work, such as a page that plays sounds side by side. When it is one that you could use too, the lead offers it at the end of a milestone: a card asks whether you want it as a project of its own. **Make it a project** copies the tool into a new project with its own lead, chat and folder, and connects the two, so that their leads can ask each other. Nothing changes in the first project. After **No, thanks** the lead doesn't offer that tool again. You can also ask for one yourself at any time, such as "make the sound page a project of its own", and get the same card.
- On the right you see who is doing what now, and in the **Plan** tab how the project stands.
- An answer to one of your messages is highlighted and shows your message above it. Click that to go there.
- While you are scrolled up, a button takes you back to the latest messages. It says how many have arrived since.
- "Waiting for the Lead" under your message means that nobody has answered it yet. When it is for several agents, the line names those who haven't. Only an answer that shows your message above it counts, or one to a later message; an emoji on your message is an answer too. No message is lost when the app stops.
- Agents tell you when they start something and why, when there is something to see, when something goes wrong and when they are done. They write to each other to make their parts fit together, but only the lead gives out work. What you have approved, they change only after asking you. Exact names and formats they exchange are under **Details**. Passwords and keys are hidden.
- Typed smileys such as `:D`, `;)` or `<3` show as emojis.
- React to any message with an emoji. The three you use most are one click away, and the order is updated when you open or reload the page. The agent that wrote the message and the lead get your reaction right away when they are working, together with what you wrote about that message, and the others see it the next time they read the chat. A reaction counts like words but gets no answer: for that, write. The lead and the workers react too, to your messages and to each other's, when an emoji says it all: a 👍 from Worker 1 means that it has read your message and does what you ask. The number beside the emoji says how many reacted; hover over it to see who.
- When there is something to see, they show it: a picture, a video or a sound stands right in the message, several pictures and videos share a small grid where a click opens one in full, and any other file can be opened there. After a fix you see before and after.

### Commands

Type `/` in the message box. Without the slash, a word such as "stop" is an ordinary message to the lead.

- `/stop` stops everyone at once: their files stay, but a test that was running starts over later. `/pause` lets everyone finish what they are at, which can take a while, and starts nothing new. If that takes too long, press the button in its place, **Pause now**, or send `/pause-now`: everyone writes down where they are and stops, after 3 minutes at the latest. Only a test that needs longer starts over later. `/resume` continues after any of them, from those notes. The header buttons do the same, and the pressed one shows when the app is still at it. The chat shows the app's answer to them, not the press itself. You can also tell the lead in the chat to stop all work, which does what **Pause now** does, or to go on.
- `/status` gets a short status reply from the lead, or from the worker you tag while it is working.
- `/how`, `/why` and `/teach` get the lead to explain, from the project's own history, how something works, why it was done that way, or the idea behind it. They change nothing.
- `/correct` asks the lead to prevent a recurring project mistake with a checked fix.
- `/eta` asks the lead how long the milestone still takes. It counts in the time agents need, with all that work side by side, and goes by how long they really took for earlier milestones in all your projects. The lead also says it on the start card, when a milestone begins and when a new plan changes it.
- `/approved` gets you the latest pictures and videos you approved as one download, ready to [pass on](#pictures-and-videos-to-pass-on). Add words to narrow it, such as `/approved only the videos`.
- `/model` opens the project's settings. `/open` opens the delivered app.
- Any active skill can be sent as `/skill-name` plus your text. Tag an agent to send it to that agent. Otherwise it goes to the lead. In the Shop it goes with your request. The menu lists the skills meant to be typed, such as `/ketchup`, `/sharpen` and `/tdd`.

### How much agents talk

**Settings** > **General** > **Agent chatter**:

- **Tell me what they do** (default): agents write as described above. When a project's workers and its lead have written nothing for 10 minutes, the app asks one of them how far it is, and it tells you in a sentence. If the app can't even reach it for another 10 minutes, it says so in the chat, because that agent may be stuck.
- **Only what matters**: agents write to you only when something goes wrong, when the plan changes and when they answer you. They still write to each other when their work needs it.

### Messages

You can attach up to 10 files of up to 250 MB each (paste them, use **+**, or drop them anywhere in the window), which the message box shows before you send them and the agents can open, reply to a message with or without a ping, edit or delete your own messages, react, pin, mark as unread and copy a link to a message.

You can edit or delete a message also when an agent has it already. A message no agent has read yet is simply gone, or read as you changed it. One that an agent has read is taken back: the agent hears at once that you deleted it, doesn't answer it any more and drops what it was doing only because of it, and the lead takes unfinished work that came only from it out of the plan. After an edit the agent gets the new text and goes by that. When you delete your answer to an agent's question, the question is open again. What is finished stays, and once it is delivered, nobody is told of a deletion. If you want it undone, say so in a new message.

Desktop notifications for mentions and deliveries appear while the tab is in the background. Turn them off in **Settings** > **General**.

### Pictures and videos to pass on

Send `/approved`, or ask the lead in your own words. The command is answered beside the running work, also while the project is paused. The lead looks through everything the agents sent, takes the newest version you said yes to of each, by an answer on its card, an emoji or in words, and sends them as one message. **Download all as zip** gives you one archive with a clear name for each file, ready to send to others. Of a large collection the chat shows the first few; the last, blurred one says how many more there are and opens them all, one by one. The message also says what is missing because you haven't approved it yet.

## Images

Ask for a picture in the Shop or a project chat, and it is made and posted in the chat. Pictures you attach serve as references. The agents choose how: a diagram, a chart or an icon is often best drawn with code, and a scene, a texture or a changed photo best generated. You can also say which you want.

Only Codex generates images. The lead and workers that run on Claude can ask it for one: they describe the picture, add references such as a design you approved, and look at the result before you see it. Without Codex signed in and allowed by the cost profile, agents draw with code, and image parts don't switch provider.

## Removing a project

**Remove project** is in the project settings. The confirm box and the chat say exactly what happens:

- A project Slop Machine created: its folder is deleted.
- A project you added, or one made of a tool from another project: the folder's current state, including your later commits and unsaved edits, is saved on a local branch named `slop-machine/before-remove-…`. Then the folder goes back to the branch and commit it had when you added it, and Slop Machine's local branches are deleted. Files you hadn't committed stay in the folder as they are. Only where the project's commits changed the same lines a file goes back too, and the Shop names it: your version is on the saved branch. Submodules go back the same way, with only what they have locally; Remove never fetches or clones.
- Ignored files, such as Unity's `Library` folder, and anything already pushed stay.
- Slop Machine's own copies of the project are cleaned up. Unsaved work in them is saved on archive refs first.

The project disappears once its work has stopped and its folders are back. The Shop then says what was done. Remove changes nothing and says why in the project's chat when another project is inside the folder. Stop a running app first. Slop Machine deletes one of its branches only if it is still exactly where Slop Machine left it.

When Git can't put a folder back, for example because a merge or rebase is in progress or an ignored file sits where a restored file must go, the project stays in Slop Machine and its chat gives Git's own message, naming what to move. Your work is already saved on the backup branch. Press Remove again once that is fixed: it picks up where it stopped, also after Slop Machine was stopped halfway, and reuses the backup branch.
