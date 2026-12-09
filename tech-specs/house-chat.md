# Jaggery: a chat for the whole house on the page (track C)

**Status: agreed 2026-11-22, with the proposed answer to each decision below; C1 to C4 and C6 to C9 built; C5, a week of use in a real house, is next. Threads and agents in the chat (C10, C11) agreed 2026-12-08, coming.** Slices become issues when the work is ready for review.

**Goal:** someone who has just installed Jaggery can talk to a model on the page, without setting up another app. It is one conversation the whole house shares. It fits whatever context the model really runs with, down to 8k, so nothing is cut off without anyone noticing. It remembers facts the house chose to keep, and anyone can see, delete or clear them.

**Done when:** on a house where `laptop` runs Ollama with an 8k context and a 4B model:
- someone on a phone opens `jaggery.local` and chats in the Chat tab, with answers streaming in;
- 40 turns later, no request has been longer than the context the runtime reports (checked against the runtime's own prompt token counts);
- a fact added to memory at turn 1 is still used at turn 40;
- a fact deleted from memory is not used in the next answer;
- switching to a 64k model on `desktop`, or to an allowed hosted model, and back again works in the same conversation;
- "Clear conversation" and "Clear memory" leave nothing behind on disk.

## Why this belongs in Jaggery, and where it stops

Today a new house has `ai.local` and nothing to talk to it with, until someone also installs Open WebUI or similar. A chat on the page closes that gap. It is the quickest way to see the house's models working.

It started as a **test drive, not a chat app**: one conversation, a short list of memory facts and a model picker. Since then the house's agents (`jag agent add`) arrived, with their own instructions, skills and tools, and they had nowhere on the page to be talked to. A chat app pointed at `ai.local` can use them, but each one brings its own agents, tools and document search that do what Jaggery already does. So the chat now also keeps **threads**, and an agent can be picked like a model (C10 and C11, below). It has:
- threads: many conversations, each with its own model or agent, listed and searchable;
- a short list of memory facts, shared by every thread;
- a picker of the house's models and agents.

It still has no accounts, no file uploads, no tools beyond reading the house's shared folders (agents bring their own), no images and no prompt library. A house that wants those gets a link to install a chat app, and `chat.local` for it ([app-names.md](app-names.md)). Requests for those go to that app, not here. This stays inside "Jaggery doesn't install or manage apps" ([ROADMAP.md](../ROADMAP.md)): the chat is part of the page, not an app Jaggery installs.

## How it works

```
phone ── jaggery.local, Chat tab ──▶ any machine's page ──(mutual TLS)──▶ the chat's machine
                                                                         │ thread, summary, memory on disk
                                                                         │ builds each prompt to fit
                                                                         └──▶ ai.local routing, as any app's request
```

- **The chat lives on one machine.** It starts on the name holder when the chat is first used, and that machine is recorded in house state. Every other machine's page forwards chat requests to it over mutual TLS, the way `jag files` reaches a share on another machine. If that machine is away, the tab says so and names it. Nothing is copied between machines. See decision 1.
- **Prompts are built on the chat's machine**, then sent through the same routing and hosted rules as any other request. They appear in the activity log as the app "chat", and hosted ones appear in `jag outbound`.
- **Each thread and its summary are state,** one file per thread in `chat-threads/` in the state directory (see [Threads](#threads)).
- **Memory and saved chats are plain files** in the chat folder, `chat/` in Jaggery's state directory on the chat's machine: `memory.md`, and one Markdown file per saved chat under `saved/`. They are the house's notes, readable by people and other apps, so they are not versioned state.

## Fitting the context

Each request is built from fixed slots:

| Slot | At 8k | At 64k or more |
|---|---|---|
| Instructions to the model | about 300 tokens | about 300 tokens |
| Memory | up to 500 | up to 2,000 |
| Summary of older turns | up to 600 | up to 4,000 |
| Recent turns, word for word | what's left | what's left |
| Kept free for the answer | 1,500 | 4,000 |

Slot sizes are set as fractions of the context, with these limits.

- **Use the context the runtime is running with, not the one the model was trained with.** Ollama's `/api/show` reports what the model was trained with: 262,144 for a Qwen3 4B. Its `/api/ps` reports the value in use, for example `context_length: 8192` when `OLLAMA_CONTEXT_LENGTH=8192` is set (checked on Ollama 0.33.3). When a prompt is too long, Ollama silently drops its start. So the training value is the wrong one to plan with. LM Studio and llama.cpp report the loaded context too. These values are learnt in slice C1, which is also what H1 ([#15](https://github.com/jaggery-dev/jaggery/issues/15)) needs for `/v1/models`.
- **Don't force a context size on the runtime.** Sending Ollama a `num_ctx` that differs from the loaded model's makes it reload the model. That takes seconds to minutes, and other apps using the model would wait too. Fit the prompt to what is loaded instead.
- **A model that isn't loaded yet** gets 4,096 tokens until a runtime reports the real value.
- **The same model on several machines** may run with different contexts, for example 8k on `laptop` and 64k on `desktop`. Routing picks the machine after the prompt is built, so plan for the smallest context among the machines that could serve it.
- **Hosted models** use the context window listed for them in the provider's config, which is new in C1. If none is listed, they also get 4,096.
- **Counting tokens without a tokenizer.** Start from a cautious estimate of 3 characters per token. Correct it per model from the prompt token counts the runtime returns with every answer. Jaggery has no tokenizer, and taking on one per model family isn't worth a dependency.
- **Older turns are summarised after the answer, not before it.** On a slow GPU (about 25 tokens a second), summarising inside the request would add 20 to 30 seconds to that turn. So once an answer is finished, the chat's machine folds the oldest turns into the summary while the person reads. If the next message arrives first, the oldest turns are left out of that request instead of being summarised in it.
- **The summary is made by the model in use.** If that is a hosted model, the turns being summarised already went to that provider, so nothing new leaves the house. The summary request is logged and counts against the spend cap like any other.
- **Switching to a smaller model** just means fewer turns fit word for word. If the summary is over its slot for the smaller model, it is summarised again.
- **The full conversation stays on disk until it is cleared,** so a summary never loses what the page shows. The page shows every turn. A thin line marks where the model starts seeing only the summary.

## Threads

Added 2026-12-08 (C10).

- **A thread is one conversation:** its turns, its summary, its model or agent, and a title. Everything under [Fitting the context](#fitting-the-context) applies to each thread on its own.
- **The title** is the first words of its first message, until someone renames it.
- **One file per thread,** `chat-threads/<id>.json` in the state directory, where the conversation was. Not in the chat folder: a thread changes every turn and is the chat's working state, as before. The learnt token ratios, which are per model and not per thread, move to `chat-ratios.json`.
- **The list** shows every thread, most recently used first, with its title, model or agent, and when it was last used. A search box finds threads by words in their title or turns. Searching is a person looking through the house's own threads; nothing is judged or filtered ([decisions.md](decisions.md#agents-and-content-cmdjagmcpgo-internalshares-internalhosted)).
- **New thread** starts an empty one with the model or agent picked in it. **Rename** and **Delete** act on one thread. Delete really deletes, as Clear did. **Save** still writes the thread to `saved/` as Markdown.
- **Each device opens the thread it was last on,** kept in the browser, and the newest thread otherwise. `#/chat/<id>` links to a thread.
- **One answer per thread at a time.** Two people in two threads are answered at once; the router queues them where a machine is busy. Older turns are summarised one thread at a time, after each answer.
- **Threads are never pruned.** People delete them.
- **The first start with threads** turns the existing conversation into the first thread, then deletes `chat-conversation.json`. A build from before threads, after a rollback, starts with an empty conversation; the threads stay on disk for the next update. No state schema change: older builds ignore `chat-threads/`.
- **Mixed builds.** A request without a thread, from an older page, goes to the most recently used thread. A newer page reaching a chat machine without threads gets the existing "runs an older Jaggery" message.
- **`jag chat here`** copies every thread, memory and the saved chats. The 64 MB limit covers threads and saved chats together. `jag chat` reports the number of threads.

## Agents in the chat

Added 2026-12-08 (C11).

- **The picker lists the house's agents** under their own heading, as `agent/<name>` with their description and machine: the same list `/v1/models` gives apps.
- **A thread with an agent sends its requests to `agent/<name>` through `ai.local`,** like any app. The agent's machine adds its instructions and skills and runs its tools and MCP servers ([house agents](house-agents.md)). The activity log shows the agent, from the app "chat".
- **What the chat sends an agent:** memory, the summary and the recent turns. Not the chat's own instructions (the agent has its own), not the house's skills, and not the shared folders' tools: an agent reads the shares its file names, as for any app.
- **Fitting the context.** The chat plans with the agent's model's context, as for that model, less what the agent adds in front: its instructions and skills, which its machine reports with the agent (a new `prompt_chars` in the agent's entry in the inventory, added without a protocol change), and room for its tools' definitions. An agent whose model isn't known plans at 4k, as any model.
- **Leaves the house.** An agent whose model is hosted is marked "leaves the house: <provider>", as hosted models are.
- **Tool calls aren't shown in the thread.** The agent runs them on its own machine; `jag agent log` and `jag activity` show them. Showing them as the answer streams can come later.
- **An agent that is removed** leaves its threads as they are: they say it is no longer in the house, and another model or agent can be picked.

## Memory

- **Memory is a list of short facts** that goes into every request, in every thread. For example: "The house is in Leeds", or "Alex is vegetarian".
- **It is one file, `memory.md`, one fact per line.** Empty lines and lines starting with `#` are ignored, and a leading `- ` is dropped. The file is read fresh for every request, so an edit made in an editor or through a writable share counts straight away.
- **Only people add to it,** with a "Remember" button on any message, or by typing into the memory panel. The model does not write to memory in this version. This keeps text from a web page or a model's own words out of memory.
- **The memory panel shows every fact,** each with a delete button, plus "Clear memory" with one confirmation.
- **If memory doesn't fit its slot,** the page says so when someone adds a fact: "Memory is full for 8k models: delete a fact or use a bigger model." It doesn't drop facts without telling anyone.
- **Clearing really deletes.** Facts and turns are removed from disk, not hidden. Hosted requests stay in `jag outbound` for 30 days, as they always do. The page says this next to both clear buttons. If the chat folder is shared writable, `jag files restore` can bring back what an agent changed through the share, so the memory panel says so.

## Saved chats and sharing the chat folder

- **"Save conversation"** writes the conversation so far to `saved/<date> <first words>.md`. "Clear conversation" offers to save first. The page has no list of past chats: they are files.
- **A person shares the folder, at a terminal:** `jag share add <chat folder> --name chat`. The Chat tab shows the command with the real path. Jaggery never shares it by itself ("agents read; people decide").
- **Read-only is the default, and the one the docs recommend.** A writable share lets an agent add to `memory.md`, and text an agent read on a web page then reaches every future prompt. That is the way in that "only people add to memory" closes. Someone who wants agents to keep the house's memory can still use `--writable`; the docs say what that allows.
- **The live conversation isn't in the folder.** It changes every turn and is only the chat's working state.
- **Moving the chat** (`jag chat here`) moves the folder. The share stays on the old machine until a person removes it, and the move says to add it again on the new machine.
- **Saved chats are never pruned.** People delete them as files.

## Reading the shared folders (C7, added 2026-11-23)

The chat is an MCP client of the house's own server (`ai.local/mcp`, [shared-folders.md](shared-folders.md)), like any agent.

- **Only the tools the server marks read-only** (`list_shares`, `list_dir`, `read_file`, `search`) are offered, and the chat refuses any other tool name a model sends back. Changing files is only through skills that keep a file (C9), never these tools.
- **Only models from the house that say they call tools** (Ollama's `tools` capability), **at 8k or more.** Hosted models get no tools, so the house's files don't leave it through the chat. At 4k the definitions (about 700 tokens) would take too much of the context.
- **What a tool returns is for that answer only.** It isn't kept in the conversation, so a file read once doesn't fill every later request. The answer records what was read ("read_file recipes/pasta.md"), and the page shows it.
- **A tool result is cut to what fits** with room left for the answer, and says it was cut. At most four rounds of tools per answer.
- **Reads are logged** by `jag files log` under the app "house chat", on the machine holding the share.
- **No shares, no tools:** nothing is offered and no context is spent on them.

## Skills (C8, added 2026-11-24)

The house can give the chat skills: instructions it follows when a message fits, written as files in the shared folders.

- **A Skills file is any Markdown or text file in any share whose name contains "skills"**, in any case: `House Skills.md`, `kids/story-skills.txt`. Found with the shares' own search and read through them, so every read is in `jag files log` under "house chat". Looked for again at most once a minute; at most 20 files.
- **Format:** each `## Name` heading starts a skill; the first line after it says what it does; the rest is the instructions. A file without `## ` headings is one skill, named after the file.
- **Fitting the context:** skills get their own slot (512 tokens at 8k, up to 2,000). When every skill fits whole, they all go into the instructions, the most reliable way for a small model. Otherwise only names and descriptions go in, and a model that calls tools fetches one with `use_skill`, a tool the chat answers itself. A model that can't call tools then gets none.
- **House models only:** skills come from the shares, so a hosted model gets none, like the folders.
- **Writable shares are allowed, and said so.** An agent with a writable share can change a skill, and so what the chat is told with every message. The Chat tab marks each skill's share as writable and says this; share read-only if only people should write skills.

## Skills that keep a file (C9, added 2026-11-24)

Skills in the Goofy format keep a file: under a skill's `##` heading, `- say:` is when to use it, `- file:` the file in the same share, `- add:` `top` or `bottom`, `- line:` how an entry looks (`{text}`, and `{date}` 24-Nov, `{time}` 00:30, `{day}` Mon, `{year}` 2026), and `- done:` `check` (tick `- [ ]`) or `remove`. The same file can drive a voice assistant and the chat.

- **Three tools the chat answers itself:** `add_entry` (skill, text, optional time), `finish_item` (skill, item) and `undo_last_change`. They write only the skill's own file in the skill's own share: a model names a skill, never a path, so it can't write anywhere else.
- **Only in writable shares,** through the shares, so the old version is kept for 30 days, every write is in `jag files log` under "house chat", and `jag files restore` can undo any of them. This is the opt-in exception "agents read; people decide" already has: a share made writable by a person.
- **Only house models that call tools** get them; a hosted model gets no skills at all.
- **A time the person gives** ("woke up at 00:30") is used; a time more than an hour ahead was last night.
- **Undo** reverses the chat's last change, once.
- **The history keeps each answer's tool calls and short results** (up to 300 characters each). Without them a 4B model saw "Milk has been added" in earlier answers and began saying so without calling the tool (seen on qwen3:4b, 2026-11-24); with them, 8 of 8 changes in two live runs used the tool and matched the file.
- **Not handled:** the chat and another writer (the voice assistant) changing the same file at the same moment; the later write wins, and the earlier one is in the versions.

## Decisions

1. **Where the chat lives.** Options:
   - (a) on the name holder, moving when the holder moves, which would lose the thread on failover or need it copied;
   - (b) copied to every machine, which needs merging and is a new kind of house data;
   - (c) on one machine, recorded in house state, with the other machines forwarding to it.

   Proposed: **(c)**. It is the pattern shares already use. `jag chat here`, run at a terminal on the machine taking it on, copies it there; the old machine then deletes its copy.
2. **Who can use it and see it.** Proposed: **everyone on the home network**, consistent with "the home network is trusted" ([decisions.md](decisions.md#trust-internalidentity-internalhouse)). The tab says, above the conversation and memory: "Everyone on this network can read this conversation and its memory." Per-person conversations wait for keys (K1, [#14](https://github.com/jaggery-dev/jaggery/issues/14)).
3. **Which models.** Proposed (since C10, the choice is per thread, not the house's; since C11, agents can be picked too):
   - The default is a model from the house: an approved chat model already loaded (the smallest, if several are), else the smallest approved one.
   - The picker lists every approved house model, then allowed hosted models under their own heading: "Leaves the house: <provider>".
   - The choice is the house's, kept with the conversation. It is not per device.
   - Hosted models can be picked only from the chat's machine's providers until X6 ([#11](https://github.com/jaggery-dev/jaggery/issues/11)) lets every machine use them.
4. **Can the page change memory and the conversation, given "agents read; people decide"?** These are the house's own notes, not trust, models or shares, so editing them from the page is allowed. Proposed:
   - The chat's write endpoints refuse cross-site requests, so a web page in someone's browser can't clear or fill memory. The LAN port's guard (`internal/languard`) already does this for every change.
   - They are not part of `ai.local` and not offered over MCP, so an agent has no documented way in.
   - Any device on the home network can still call them. That is the same trust the page already has.
5. **What the chat doesn't do to content.** It doesn't inspect, filter or classify what is typed ([decisions.md](decisions.md#agents-and-content-cmdjagmcpgo-internalshares-internalhosted)). "Remember" is a button, not a phrase the chat watches for.
6. **Streaming and stopping.** Answers stream. A Stop button cancels the request upstream. A stopped answer is kept as far as it got, marked "stopped".
7. **A second device typing at the same time.** Proposed: one request at a time. A second device sees "Someone else is asking; wait for the answer" and the answer streaming in, not a second thread. Showing it live on every open page can wait until it is wanted. Since C10: one request at a time **per thread**; a second device can start or pick another thread.
8. **Threads, after starting as one conversation** (2026-12-08). Options:
   - (a) keep one conversation and leave threads to chat apps, as first agreed;
   - (b) threads in the chat, with agents in the picker;
   - (c) threads per agent, each agent with its own list.

   Agreed: **(b)**. The house's agents need somewhere to be talked to that doesn't bring a second agent platform. Threads are what a person needs to keep several conversations with them; per-agent lists (c) would tie a thread to one agent for life, when switching model mid-thread already works. Memory stays one list for the whole house.

## Slices

| Slice | What | Done when |
|---|---|---|
| **C1** | Each runtime's loaded context per model, in the inventory. Hosted providers' configs gain a `context` per model. Shared with H1 ([#15](https://github.com/jaggery-dev/jaggery/issues/15)). | `jag models` shows the context in use: 8k on a machine running at 8k, even though the model was trained with 256k. |
| **C2** | `internal/chat`: slots, token estimate and correction, the thread and summary on disk through `internal/compat`, summarising after the answer, the chat's machine and forwarding. | Table tests for the budget at 4k, 8k and 128k. A scripted 40-turn conversation in the test house never goes over the reported context, using the fake runtime from Q2 ([#9](https://github.com/jaggery-dev/jaggery/issues/9)). |
| **C3** | Memory in `memory.md`: add, list, delete and clear, with its slot and the "memory is full" message. Saved chats. | Tests show a fact deleted before a request is not in that request, and a fact added to the file by hand is in the next one. |
| **C4** | The Chat tab on the page: conversation, streaming, Stop, model picker, memory panel, the clear buttons and the privacy notes. Works at phone width. | A phone on the Wi-Fi completes the done-when above. |
| **C6** | Sharing the chat folder: the command on the Chat tab, the docs on read-only and writable. | An agent given `ai.local/mcp` reads `memory.md` and a saved chat, and both reads show in `jag files log`. |
| **C7** | Reading the shared folders, above. | A house model asked about a recipe in a share reads the file and answers from it; `jag files log` shows the read; no write tool is ever offered or run. |
| **C8** | Skills, above. | A skill in `House Skills.md` in a share changes how the chat answers a message that fits it; the tab lists it with its file; `jag files log` shows the reads. |
| **C9** | Skills that keep a file, above. | "We're out of milk" adds `- milk` to Grocery.md in a writable share; "bought milk" removes it; "undo that" puts it back; each write is in `jag files log`. |
| **C10** | Threads, above: one file each, the migration from the one conversation, the list, search, new, rename, delete, one answer per thread, `jag chat here` and `jag chat`. | Two devices talk in two threads at once; each keeps its own model and summary; a thread found by a word in its third turn; a deleted thread leaves nothing on disk; an existing conversation becomes the first thread; `jag chat here` moves every thread. |
| **C11** | Agents in the picker, above, and `prompt_chars` in the agents' inventory. | A thread with `agent/kitchen` answers with the agent's skills, its MCP calls are in `jag agent log`, and a 40-turn thread with it never goes over its model's context. |
| **C5** | A week of use in a real house at 8k: how good the summaries are with a 4B model, the slot sizes, and whether a fact goes missing. | Notes in this spec and any slot changes. Then the docs, in `docs/how-to/`. |

## Questions to settle in C5

- Are 4B models good enough at summarising for the summary to help, or does keeping only the latest turns do as well at 8k?
- Is 500 tokens of memory enough for a house, or does it need more and a smaller summary slot?
- Do people expect the model to remember on its own? If so, the model could suggest facts for a person to approve in a later version. Never automatic.
