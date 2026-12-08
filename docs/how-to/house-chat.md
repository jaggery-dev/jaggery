# Chat with the house's models

The Chat tab on the page (`jaggery.local`) keeps threads for the whole house: as many conversations as you like, each with its own model or one of the house's [agents](house-agents.md). It uses a model from the house unless someone picks another, and nothing needs setting up. For file uploads, images or accounts, install a chat app such as Open WebUI and point it at `ai.local`.

**Everyone on the home network can read every thread and the memory.** There are no accounts. Don't put anything in it you wouldn't say in the kitchen.

## Threads

- **New thread** starts an empty one with the model in the picker. What you send first becomes its title; **Rename** changes it.
- The **Threads** list shows every thread, most recently used first, with its model, when it was last used and how many turns it has. Type in **Find a thread** to list only the threads with all those words in their title or turns.
- Each device opens the thread it was last on. A thread's address, `jaggery.local/#/chat/<id>`, opens it on any device.
- One question at a time in each thread. Someone asking in another thread is answered at the same time.
- **Delete** deletes the thread from disk for everyone; press **Save** first to keep a copy.
- Threads are never deleted by themselves.

## Models and context

- The default model is one from the house: one already loaded if there is one, the smallest otherwise. The model list on the tab shows every approved model, then any hosted models under "Leaves the house".
- Each thread keeps its own model, and you can change it at any point in the thread. Picking one also makes it the model new threads start with. It is the house's choice, not a device's.
- Each request is fitted to the context the model really runs with, as its runtime reports it (`jag models` shows it, for example `loaded, 8k context`). A model that isn't loaded is planned at 4k until its runtime says. For hosted models, list each model's context in `providers.json` ([hosted models](hosted-models.md)).
- When a thread gets too long for the model, its oldest turns are summarised after an answer, while you read. The tab still shows every turn; a dashed line marks where the model starts seeing only the summary.
- Someone looking at the same thread from another device sees the answer being written. Stop ends the answer from any device, and keeps what was written so far.

## Agents

The model list also has the house's agents (`jag agent add`), under **Agents**. Pick one to talk to it in a thread, as you would pick a model.

- The agent follows its own instructions and skills, and uses its own tools and MCP servers, on the machine that has it. The chat sends it memory, the summary and the thread's turns, and leaves out its own instructions, the house's skills and the shared folders' tools.
- Its tool calls aren't shown in the thread: `jag agent log` on the agent's machine and `jag activity` show them.
- Each request is fitted to the context of the agent's model, less what the agent adds in front: its instructions, skills and tools. Older turns are summarised with the agent's model directly.
- An agent whose model is hosted is marked "leaves the house".
- If an agent is removed, its threads stay: pick another model or agent to carry on.

## Reading the shared folders

When the house shares folders ([shared folders](share-folders.md)), the chat's model can read them to answer: ask "what's in our pasta recipe?" and it looks. Each answer says what it read, and every read is in `jag files log` under "house chat".

- It only reads them. The one way it changes files is through skills that keep a file, below.
- Only models from the house that can call tools, with at least an 8k context, read the folders. The tab says so when the model in use can. Hosted models can't, so the house's files don't leave it through the chat.
- Everyone on the network can ask the chat about anything in the shares, and see the answers. Only share folders the whole house may read.
- A file too long for the model's context is cut, and the answer is told so.
- Small models look more reliably when a question names the share ("in the recipes share, …"). A wrong answer stays in the thread and a small model may repeat it: start a new thread if it keeps refusing.

## Skills

Skills are instructions the chat follows when a message fits them: how to plan the week's dinners, which bins go out, how to tell the kids a story. Write them in any shared folder, in a Markdown or text file whose name contains "skills", such as `House Skills.md`:

```markdown
# House skills

## Meal planner
Plans a week of dinners for the house.
Ask who's eating, check memory for diets, then give 7 dinners and one shopping list.

## Bin day
Says which bins go out this week.
Recycling and general waste alternate weekly; recycling was out on 18 November.
```

Each `## Name` heading starts a skill; the line after it says what it does; the rest is the instructions. The Chat tab lists the skills it found and the file each came from. Changes are picked up within a minute.

- When all the skills fit the model's context they all go with every message. When they don't, the model sees their names and fetches the one it needs, which only models that can call tools can do.
- Only models from the house use skills. Hosted models don't, as with the folders.
- In a writable share, agents can change the skills, and so what the chat is told. The tab says so. Share the folder read-only if only people should write skills.

### Skills that keep a file

A skill can keep a file: a shopping list, a to-do list, a diary. Write it in the same format a voice assistant can use:

```markdown
## Grocery

- say: we need, we're out of, buy; bought something
- file: Grocery.md
- add: bottom
- line: - {text}
- done: remove
```

- `file` is in the same shared folder as the Skills file. `add` is `top` (newest first) or `bottom`. `line` is how an entry looks: `{text}` is the item, and diaries can use `{date}` (24-Nov), `{time}` (00:30), `{day}` (Mon) and `{year}` (2026). `done` is `check` (ticks `- [ ]`) or `remove`.
- "We're out of milk" adds `- milk`; "bought milk" removes it; "undo that" reverses the chat's last change. "The baby woke up at 00:30" uses that time.
- It changes only the skill's own file, and only when the folder is shared with `--writable`. Every change keeps the old version for 30 days (`jag files versions`, `jag files restore`) and is in `jag files log` under "house chat".
- Only models from the house that can call tools change files.

## Memory

Memory is a list of short facts that goes into every request, in every thread, such as "Alex is vegetarian" or "The house is in Leeds".

- Add a fact in the Memory panel, or press **Remember** on a message and edit it down to one fact.
- Delete a fact with its **Delete** button, or all of them with **Clear memory**.
- Memory is limited to a share of the model's context (about 500 tokens for an 8k model). The tab says when it is full: delete a fact, or pick a model with a bigger context.
- Clearing deletes the facts from disk. Requests already sent to hosted models stay in `jag outbound` for 30 days, as every hosted request does.

## Saved chats

**Save** writes the thread so far to a Markdown file in the chat folder, for people and agents to read. Saved chats are files, not threads: the Threads list doesn't show them.

## The chat folder

Memory and saved chats are plain files in the `chat` folder of the state directory on the machine that holds the chat (for example `~/.config/jaggery/chat` on Linux):

```
chat/
  memory.md          one fact per line; lines starting with # are ignored
  saved/
    2026-11-22 1530 plan the weekend.md
```

You can edit `memory.md` by hand. The chat reads it for every request.

To let the house's agents read memory and saved chats, lend the folder, on the machine that holds the chat:

```sh
jag share add ~/.config/jaggery/chat --name chat
```

It is the one folder inside the state directory that can be lent. Keep it read-only. With `--writable`, an agent can add to `memory.md`, and whatever it adds goes into every request after that, including text the agent picked up from a web page. Changes made through a writable share keep old copies (`jag files restore`), so a cleared fact may still be recoverable from them.

## Where it lives

The chat lives on one machine: the name holder when it is first used. Every machine's page reaches it there. If that machine is off, the tab says so.

```sh
jag chat          # where it lives, its threads, memory and folder
jag chat here     # move it to this machine
```

`jag chat here` copies the threads, memory and saved chats to this machine; the old machine then deletes its copy. If the old folder was shared, lend the new one.
