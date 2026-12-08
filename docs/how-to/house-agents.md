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
- `skills`: skills from the folder's `skills/`. They go into the agent's instructions whole, in the order given, up to about 2,000 tokens; `jag agent add` says if one is left out.
- The text after the second `---` is the agent's instructions.

Other fields Claude Code reads, such as `color` or `hooks`, are ignored. `tools` and `mcpServers` are read but not used yet: agents can't call tools in this version.

## Add it

On the machine that has the folder:

```sh
jag agent add ~/agents/kitchen      # a folder, a Claude Code plugin, a folder with .claude/, or one agent file
jag agent                           # every agent in the house
jag agent remove kitchen            # stop offering it; the files stay
```

`jag agent add` shows what the agent will use, and anything in its file that Jaggery leaves out.

## Use it from an app

Pick `agent/kitchen` as the model, on any machine's `http://ai.local/v1`. It is listed in `/v1/models`. The agent's instructions and skills go before the app's own messages; the app's other settings are kept.

The files are read for every request, so an edit to the instructions or a skill applies to the next one. If the machine holding the agent is away, requests for it fail and say which machine to check.

An agent doesn't take an app's own tools: a request that offers tools is refused. Pick the model directly for that.

## What to know

- Anyone on the home network can use an agent, as with every model on `ai.local`.
- If the agent's folder is in a writable share, models and agents can change its instructions through the share. `jag agent add` warns about this. Share it read-only if only people should change it.
- `jag activity` shows each request as `agent/kitchen (qwen3:8b)`.
