# Give the house a ready-made agent

An agent is a model with instructions and skills, set up once at a terminal. Every app in the house can then use it as a model named `agent/<name>` on `http://ai.local/v1`, with nothing to set up in the app.

Agents are written the way Claude Code writes them: an agent file, `agents/<name>.md`, and Agent Skills folders, `skills/<name>/SKILL.md`. Agents and skills made for Claude Code, or shared online in that format, work with little or no change.

## Write an agent

A folder like this:

```
kitchen/
  agents/kitchen.md
  skills/meal-plan/SKILL.md
```

`agents/kitchen.md`:

```markdown
---
name: kitchen
description: Plans meals and answers cooking questions.
model: qwen3:8b
skills: meal-plan
---
You help the household plan meals. Keep answers short.
```

`skills/meal-plan/SKILL.md`:

```markdown
---
name: meal-plan
description: Use when someone asks what to cook this week.
---
Pick five dinners for the week, one with fish, none repeated from last week.
```

- `name`: lower case letters, digits and hyphens. Apps use it as `agent/kitchen`.
- `description`: what the agent is for.
- `model`: a model from `jag models`, or an allowed hosted model. Leave it out, or write `inherit`, for the house's default: an approved model already loaded somewhere (the smallest, if several are), else the smallest approved one.
- `skills`: skills from the folder's `skills/`. They go into the agent's instructions whole, in the order given, up to about 2,000 tokens. A skill that doesn't fit is listed by its name and description, and the model fetches it with the `use_skill` tool when it needs it. A model that can't call tools goes without it; `jag agent add` says which skills that affects.
- `tools`: the tools the agent may use, below. Leave it out for all of them.
- `disallowedTools`: tools it may not use.
- `maxTurns`: how many times one answer may go back to the tools, from 1 to 8. The default is 4.
- The text after the second `---` is the agent's instructions.

- `mcpServers`: MCP servers the agent uses, by the name a person added them under, below.
- `shares`: the shared folders the agent may read, by name, or a file or folder inside one, such as `family/Recipes`; below. Leave it out for all of them.

Other fields Claude Code reads, such as `color` or `hooks`, are ignored.

## Tools

An agent can read the house's shared folders ([shared folders](share-folders.md)), with the same read-only tools an MCP client gets: `list_shares`, `list_dir`, `read_file` and `search`. Claude Code's `Read`, `Grep`, `Glob` and `LS` mean the same ones; `Write` and `Edit` mean `write_file`, below, and `Agent` means `ask_agent` ([below](#agents-that-ask-other-agents)). Other Claude Code tools, such as `Bash` or `WebSearch`, have no equivalent and are left out.

- Tools are offered only to models in the house whose runtime says they can call tools, with at least an 8k context. `jag models` shows both. A model that isn't loaded yet, so its context isn't known, gets them too. Any other model gets the instructions and skills, without tools.
- **`shares` narrows the shared folders to the ones it names**, for any model. The agent is told only of those, and a call to any other share is refused. `shares:` with no names means none.
- **An entry can be a file or folder inside a share:** `shares: family/Recipes, family/Todo.md`. The agent then uses only those. Reading anything else in the share is refused. Listing or searching the share's top folder shows only the named files and folders.
- **On a hosted model, an agent reads only the shares its file names.** Files it reads from them go to the provider, outside the house. Naming the shares in the file, and adding it with `jag agent add`, is the choice to send them. `jag agent add` says where the files go, and `jag outbound` keeps each request. An agent on a hosted model that names no shares gets no shared folders. It can still fetch its own skills with `use_skill`.

  ```markdown
  ---
  name: kitchen
  description: Plans meals.
  model: example/small-model
  shares: recipes
  tools: Read, Grep
  ---
  ```

- **An agent changes files only when its file asks to and a person allowed it.** It gets `write_file` when all three are true:
  - its `tools` name `Write`, `Edit` or `write_file` (never by default);
  - its `shares` name the files or folders it may change;
  - the share was added with `--writable`.
  
  It writes only there, and never gets `delete_file`. `jag agent add` lists what it may change. For example, `shares: family-share/Todo.md, family-share/Grocery.md` with `tools: Read, Edit` lets it keep those two lists and nothing else.
- **Every change can be undone.** `write_file` replaces the whole file, and the old one is kept for 30 days. `jag files versions <share> <path>` lists the old copies, and `jag files restore <share> <path>` puts one back. Each change is in `jag files log` under `agent/<name>`.
- With `read_file` alone, a model has to guess file names. Give it `search` or `list_dir` too (`Grep` or `Glob` in Claude Code's names). The agent is told which shares exist.
- What `jag agent add` recorded is the most the agent can use. An edit to the file can narrow its tools and applies at once; to give it more, run `jag agent add` again. That includes a share or server it names that it didn't when it was added, or a share's whole folder where it named one file. `jag agent` marks an agent whose file asks for more.
- Every read is in `jag files log`, under `agent/<name>`.

## Agents that ask other agents

An agent can hand tasks to the house's other agents, so one agent can break a request into parts and ask the right agent for each. It gets the `ask_agent` tool when its `tools` name `Agent` (`Task` and `ask_agent` mean the same), never by default:

```markdown
---
name: orchestrator
description: Breaks a request into tasks and asks the right agents.
tools: Agent
---
Break the request into tasks. Ask the agent that fits each one, and put their answers together.
```

- **`Agent` alone means every agent in the house,** read again for each request: an agent added later, on any machine, can be asked at once. `Agent(kitchen, household)` names the only ones it may ask.
- **The model is told each agent's name and description,** so a clear `description` is what gets an agent picked.
- **An agent asked runs with only what it may reach itself:** its own shares, servers and tools. Asking it through another agent gives nothing more than an app asking it directly.
- **An agent asked by another can't ask agents in turn.**
- **On a hosted model, an agent asks only the agents its file names.** What they answer, which can come from the house's files, goes to the provider. `jag agent add` says so, and `jag outbound` keeps each request.
- **Each ask is in `jag agent log`,** as server `agent` and the agent asked. The calls the asked agent makes are logged under it, with `agent/<name>` of the one that asked as the app.
- **Agents asked in the same step are asked at the same time,** up to four. That is quicker when they are on different machines or models; one machine's runtime may still answer them one after another. Each ask is a full answer from that agent, so a request that asks several takes a while before the app sees anything.

## MCP servers

An MCP server gives an agent tools of its own: the weather, a calendar, a home's lights. A person adds a server once, on the machine holding the agent:

```sh
jag mcp add weather https://mcp.example.com/weather --header 'Authorization: Bearer <key>'
jag mcp add home http://homeassistant.local:8123/mcp
jag mcp                    # the servers, their tools, and the agents that name them
jag mcp allow home set_light       # offer a tool that may change things
jag mcp disallow home set_light    # stop offering it
jag mcp refresh weather    # show how the server's tools changed, and keep the new list
jag mcp remove weather
```

An agent uses a server when its file names it, in `mcpServers` or with a tool such as `mcp__weather__forecast`, and it was added with `jag agent add`. To the model a server's tool is `mcp__weather__forecast`. In `tools`, `mcp__weather` stands for all of the server's tools.

- **Over HTTP only.** Jaggery doesn't run programs, so a server Claude Code starts as a local command (`npx ...`) isn't used. Run it behind an HTTP bridge and add that. A server written out in an agent's file or a plugin's `.mcp.json` isn't used either: `jag agent add` prints the `jag mcp add` command for it.
- **Read-only unless you allow more.** Agents are offered the tools the server marks read-only. `jag mcp add` lists the others as "may change things"; `jag mcp allow` offers one of them. Anyone on the home network can then ask an agent that names the server to use it, and whether its changes can be undone is up to the server. `jag mcp disallow` takes it back.
- **The tool list is kept when the server is added.** A tool the server adds later isn't offered until you run `jag mcp refresh`, which shows what changed: new tools, tools gone, tools no longer read-only (no longer offered unless you allowed them) and changed descriptions. A tool you allowed and the server dropped must be allowed again if it comes back.
- **Headers are kept in a file readable only by you,** and sent only to that server. They're never shown again. Headers aren't sent over plain `http://` to a server outside the house.
- **A server outside the house sees what the model sends to its tools,** which can include what the app asked. `jag mcp add` says so.
- **Agents on hosted models can use servers too,** because a person picked both for the agent.
- **Each call is in `jag agent log`:** time, agent, app, server, tool, the sizes each way, how long it took and whether it failed. What was sent and returned isn't logged.
- A server's text goes to the model, and could try to steer it. Add servers you trust.

## Add it

On the machine that has the folder:

```sh
jag agent add ~/agents/kitchen      # a folder, a Claude Code plugin, a folder with .claude/, or one agent file
jag agent                           # every agent in the house
jag agent remove kitchen            # stop offering it; the files stay
```

`jag agent add` shows what the agent will use, and anything in its file that Jaggery leaves out.

The AI page at `jaggery.local` lists every agent in the house: the machine it is on, its model, its skills, the tools and servers it can use, and how often it was used today. It also says what needs a person: a server the agent names that isn't added on its machine, a server whose tools aren't offered to it, and a file that now asks for more than was added. `jag agent` shows the same on the machine that holds the agent.

## Use it from an app

On the page, pick `agent/kitchen` under **Agents** in the Chat tab's model list ([house chat](house-chat.md#agents)). In any other app, pick `agent/kitchen` as the model, on any machine's `http://ai.local/v1`. It is listed in `/v1/models`. The agent's instructions and skills go before the app's own messages; the app's other settings are kept.

When the agent has tools, the machine holding it runs them before the app sees anything: it sends the request to the model, runs the tools the model asks for, and sends the results back, until the model answers. The app then gets the answer whole, or as a stream if it asked for one. Next to it is a `jaggery` field naming what the agent looked at, which apps ignore:

```json
"jaggery": {"agent": "kitchen", "looked": ["search recipes for \"penne\""]}
```

The files are read for every request, so an edit to the instructions or a skill applies to the next one. If the machine holding the agent is away, requests for it fail and say which machine to check.

An app can send its own tools too, as coding agents and some chat apps do. The model is offered them alongside the agent's. When it calls one of the app's tools, the call goes back to the app to run, as it would from any model, and the app sends the result in its next request. Some things to know:

- **The agent's own tool names win.** If an app's tool has the same name as one of the agent's, such as `read_file`, the app's isn't offered. The `jaggery` field lists it under `left_out`.
- **When a reply mixes the two**, only the app's calls are sent back. The agent's calls in that reply aren't run, and the model asks for them again if it still needs them.
- **The agent's earlier looking isn't kept.** What the agent looked at before calling the app's tool isn't in the history the app sends back. A small model can lose track of it. If that matters, pick the model directly.
- Tools must come in `tools`. The older `functions` field is refused.

## What to know

- Anyone on the home network can use an agent, as with every model on `ai.local`, and so make it call its tools.
- If the agent's folder is in a writable share, models and agents can change its instructions through the share. `jag agent add` warns about this. Share it read-only if only people should change it.
- `jag activity` shows each request as `agent/kitchen (qwen3:8b)`. An answer that used tools is one line per round, with the tools called.
