# kick-drops-farmer

Farms Kick drops and channel XP for your own account without a browser. One small program (`clawd`) watches the right live channels, claims each drop once it's reached, and serves a local API. A terminal screen (`clawd-ui.ps1`) shows what it's doing and lets you choose which drops to go after.

It finds the drops by itself: every 10 minutes it reads Kick's active campaigns and your progress, skips what you already claimed or can't finish before the campaign ends, and watches the first campaign that has an eligible channel live (right channel and right category). New campaigns show up without any setup.

## Quick start (Windows)

1. Download `clawd.exe` from the Releases page and put it in this folder.
2. Double-click `start.bat`. The first time, Notepad opens on an empty `cookies.json`.
3. In Chrome, log in on https://kick.com, open the EditThisCookie extension on that tab, click Export, paste into Notepad, save and close.
4. Double-click `start.bat` again.

`start.bat` imports the export into `accounts.json`, deletes `cookies.json`, starts `clawd` minimised and opens the screen. Next time it only starts what isn't running.

You don't need to clean the export. `clawd` keeps the few cookies Kick needs (`session_token`, `kick_session`, `__cf_bm`, `_cfuvid`, `_iidt`, `KP_UIDz`, `KP_UIDz-ssn`, `kick:ip-country:v1`) and drops the rest (Stripe, OneTrust, Mux, display preferences). `cookies.example.json` shows what an export looks like, with fake values.

Your cookies are your login. They stay in `accounts.json` on your machine, which git ignores. Never share that file or the export.

## The screen

```
powershell -File clawd-ui.ps1                                  # local clawd, English
powershell -File clawd-ui.ps1 -Lang fr                         # French
powershell -File clawd-ui.ps1 -Api http://192.168.1.10:8099    # clawd on another machine
```

It shows level and XP rate, the channel being watched and for which campaign, every active campaign with its progress, recent claims and the log. Data is reloaded every 30 minutes, or when you press Enter.

| Key | Action |
|---|---|
| Up / Down | select a campaign |
| P | make it a priority, or not (P1, P2...) |
| + / - | move it up or down among the priorities |
| R | refuse it, or allow it again |
| Enter | reload now |
| Q | quit |

Priorities are watched first, in their order, then the rest by fewest minutes left. A refused campaign is never watched but stays listed so you can allow it again. Choices are saved in `drops-prefs.json` and apply within 5 minutes.

## Adding an account by hand

```
clawd.exe -add cookies.json -name myaccount
```

This adds or updates `myaccount` in `accounts.json` with `"auto_drops": true`. Run it again with a fresh export when Kick logs you out. One `clawd` per account: don't run it on two machines with the same login.

## Other options

`accounts.json` accepts per account:

- `auto_drops`: pick drop campaigns automatically (set by `-add`).
- `drops_priority`: campaign names (or part of them) to watch first. The screen writes `drops-prefs.json` instead, which takes precedence.
- `targets`: fixed campaigns instead of auto mode, each `{"channels": [...], "category_id": N}`.
- `disabled`: keep the account but don't run it.

Without `auto_drops` or `targets`, `clawd` only farms XP: on a channel you follow if one is live, otherwise on the most watched live channel.

The API listens on `:8099` (`-dashboard ""` turns it off, `-dashboard 127.0.0.1:8099` keeps it local). `GET /api` returns the state, `POST /api/prefs` changes priorities and refusals. It has no password: keep it on your local network.

## Building

Go 1.24 or later:

```
go build -o clawd.exe .                                   # Windows
GOOS=linux GOARCH=amd64 go build -o clawd-linux-amd64 .   # Linux
GOOS=linux GOARCH=riscv64 go build -o clawd-riscv64 .     # riscv64 boards
go test ./...
```

On Linux, run `./clawd` from the folder that holds `accounts.json` and open the screen from any Windows machine with `-Api`.

## Notes

Kick no longer grants a drop on its own once the time is reached: it waits for a claim, which `clawd` sends every minute for anything reached. Some campaigns also need a linked game account on the campaign page before the reward reaches you.

Automating viewing may go against Kick's terms. Use it on your own account, at your own risk.
