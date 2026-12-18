---
name: siligo
description: |
  Connect, rename, send images/files to, or disconnect from the user's native iOS workbench (`SiliGo` / `siligod`) from a running tmux coding agent (agy, Claude Code, Codex, Pi). Use whenever the user says "join siligo", "attach siligo", "加入 siligo", "连上 siligo", "接入 siligo", "连上手机", "发到 siligo", "发到手机", "把这张图发到手机", "把截图发给我", "把图发到 siligo", "siligo 改名叫...", "改名叫...", "退出 siligo", "断开 siligo", "leave siligo", "detach siligo", or "send image to siligo". Attaching connects this tmux pane to the SiliGo iOS app so replies sync automatically via native transcripts and the user can reply or send images from iPhone straight into this pane.
---

# siligo (SiliGo · Native iOS Agent Workbench)

Connect this tmux pane to the user's `SiliGo` iOS app via the `siligod` CLI, rename the session in place, send local images/files directly to iPhone, and detach cleanly when done.

## Naming rule before attaching (IMPORTANT)

1. **If the user already gave a name** (e.g. "叫基米接入 siligo", "attach siligo as auth"): pass `--name "<name>"` directly and run `siligod attach` immediately.
2. **If the user did NOT give a name** (e.g. only said "join siligo" or "连上 siligo"): **ask the user in one short line first** before running `attach`. Do NOT silently auto-attach with a generic directory name.
3. **If the user replies "随便" / "你自己起"**: pick a short, distinctive nickname matching your current task or role (2–8 chars), then run `siligod attach --name "<name>"`.

## Attach / Connect (`join siligo` / `接入 siligo`)

```bash
siligod attach --name "<alias>" [--task "<one-line summary>"] [--pin]
# `siligod join` is an alias for `siligod attach`.
```

- `siligod` automatically detects `$TMUX_PANE` and loads `~/.config/siligod/env` (`SILIGOD_HUB_HTTP_URL`, `SILIGOD_TOKEN`, `SILIGOD_MACHINE_ID`), so it works on both the Hub machine and connected remote worker nodes without extra flags.
- After `attach` succeeds, confirm in one short sentence. **Do NOT manually call `siligod send` for normal text replies** — your replies sync to iPhone automatically through `siligod`'s native transcript watcher.

## Receiving images/files from iPhone

When the user sends an image or file from the SiliGo iOS app, `siligod` saves it locally on this machine and injects its absolute path into your pane:

```text
图片在: /path/to/media/inbox/.../xxx.png
文件在: /path/to/media/inbox/.../xxx.log
```

Read that local absolute path directly using your file-reading tool (`read_file` / `Read`) to inspect the image or file.

## Sending images/files to iPhone (`发到 siligo` / `发到手机`)

Whenever the user explicitly asks you to send an image, screenshot, diagram, or file to their phone / SiliGo (e.g. "把这张图发到手机", "发到 siligo 给我看看"):

```bash
siligod send "/abs/path/to/image.png" [--text "<optional caption>"]
# Multiple files in one message:
siligod send "/abs/path/a.png" "/abs/path/b.png" --text "前后对比"
```

- Always pass absolute file paths (or verified existing paths in cwd).
- `siligod send` auto-attaches an unattached pane by default (pass `--no-attach` to skip, `--silent` to suppress APNs push).
- Only call `siligod send` when the user asks to send files/images or explicitly wants a visual result delivered to iPhone.

## Rename (`siligo 改名叫...`)

```bash
siligod rename "<new_alias>" [--task "<optional task summary>"]
```

Updates the session's display name (and optional task subtitle) in place in the SiliGo sidebar and push notifications without disconnecting.

## Detach / Leave (`退出 siligo` / `断开 siligo`)

```bash
siligod detach
# `siligod leave` is an alias for `siligod detach`.
```

- Detaching disconnects this pane from the SiliGo iOS workbench and stops syncing future turns. It **never** kills your tmux pane or agent process.
- If the user disconnects this session directly from the SiliGo iOS app, you do not need to run `detach` again.
