# Changelog

The server and the phone app share one version: a release tag names the server, and the app
built against it carries the same marketing version.

## 2.32.2, 2026-12-29

### Server

- The CALL and PUT columns on the GEX Exposure tab are about four times as wide and show the value of the largest strikes; the header says whether that is open interest or GEX. On a narrow window they stay without values. The level labels (walls, flip) moved off the columns to the free side of the net bars.

## 2.32.1, 2026-12-27

### Server

- Proxy mode can require a shared secret (`auth.proxy.secret` or `TJ_AUTH_PROXY_SECRET`, sent in `X-Auth-Proxy-Secret`): identity headers count only when the reverse proxy added it. Set it if your proxy lets `/api/v1`, `/mcp` or the OAuth paths past its sign-in. Without a secret, sign-in works as before.
- An unknown address under `/mcp`, `/oauth/` or `/.well-known/` answers 404 instead of running the sign-in check. Behind a proxy that lets those prefixes through, a forged identity header on such an address could sign in as any user.

## 2.32.0, 2026-12-26

### Server

- Admins have a Status page: the daily backup, the MotiveWave fill mails, each TopstepX and IBKR connection, file imports and AI jobs, each with its last run and what is wrong with it. The number of problems shows on every page, next to Status in the sidebar. It also lists what only the log knew before: a fill mail that could not be read or booked, a missed backup, a file left in the import folder.
- `trading-journal restore <backup.tar.gz>` puts a backup back in one step, instead of five by hand. It checks the archive first, refuses while the server runs, and sets the current files aside instead of overwriting them. `-check` only verifies an archive.
- The journal has a search box. It finds the notes that contain every word, or a "quoted phrase", in the text, strategy, symbol or account, shows the passage with the match marked, and works together with the filters and the exports. The command palette (⌘K) offers it for anything you type; the API and the MCP tool `list_journal` take `q`.
- Download CSV on Trades gives every closed trade of the current filters, not only the page you see: times, prices, P&L, plan, R, MAE and MFE, tag, strategy and copy set.
- An API key for an agent can be given an end date when you make it. Existing keys never expire.
- Only the paired phone can mark a guardrail nudge as seen through the API; an agent key gets 403, so a script cannot hide a warning from you.
- Built with Go 1.27.5, SQLite 3.53.4 and current versions of the MCP, mail and golang.org/x libraries. Building from source needs Go 1.27.

## 2.31.1, 2026-12-26

### Server

- Starting the server no longer creates an account from an old MotiveWave fill mail that was never booked. One such mail could bring back an account you had deleted, with a position that never closes. The fill now waits in the "without a matching account" card on Accounts, where Create as mine books it. A mail that has just arrived still creates its account.
- A fill mail that arrives in the moment the server starts is processed once. It could be taken for a left-over one as well and go through twice.

## 2.31.0, 2026-12-25

### Server

- Filling in an instrument's ticks, changing a commission rate, changing an account's firm, Recompute all and moving trades between accounts now recompute the trades of whoever owns them. On a server with several users only the first user's trades followed; the others kept their old P&L with a line in the log.
- An import that adds nothing no longer announces a change. The broker polls re-send their last day every time, so every poll refreshed all open pages and pushed every phone, which fetched again and asked for the next poll.
- Balance entries, strategy edits, applied strategy drafts, a dismissed stop-and-target suggestion and a claimed e-mail account refresh the open pages, the phone and the guardrail, as their API twins did. A save that fails half-way announces the half that was written.
- Every account an import creates waits for your Confirm: its type is a guess. IBKR and AMP accounts start as Live instead of Prop · Eval, so their equity is no longer counted with the evaluations. Accounts that exist already keep their type.
- A MotiveWave export without the Order ID column is refused when it covers a period that already has fills from e-mail; it used to double them.
- Deleting an account takes its legs out of the copy sets at once.
- A lesson stays open until you mark it learned. It used to drop off the open list, the plan and the nudges after 30 days, unread.
- A closed trade with no commission rate says "no rate" instead of a dash, since its net is then its gross.
- The stop and target lab says when an instrument has no tick size and its steps are fixed ones.
- "All lessons" and the coach's trade links bring you back to the page and filters you left.
- Pages and the API no longer wait behind an import, a broker sync or the nightly backup for their reads.
- A user folder made in `imports/inbox/` while the server runs, or a user created after their folder, is picked up within a minute.
- Stopping the server finishes the import it is in and leaves waiting files in the inbox, where they used to land in `failed/` with "context canceled"; an open phone connection no longer uses up the time the AI reviews need to finish.
- `/healthz` no longer reports the database down while an import or a backup is writing.
- The equity curve, its total and the phone's Equity card follow the balance entries inside the range: a deposit, a payout, an eval reset, or the real balance entered after the automatic opening one. They showed the raw P&L from the first entry on; now they end at the figure Accounts and the dashboard show.
- The day metrics on Analytics (day win rate, best day, streaks, the daily charts) cover the same trades as the rest of the page. Without a date range they silently covered the last 30 days, and with one they dropped the first day for traders west of UTC.
- The balance shown after each trade counts from the start of an entry's day, as Accounts does; the balance form says so.
- After a break of more than 60 days the dashboard draws the 60 days up to the last trade and names the date, instead of asking for a first import.
- A planned stop on the profit side of the entry is still saved, but no longer counts as risk, so it cannot produce a flattering R. The message says so; a risk already on record stays when a stop is trailed.
- `trading-journal users reset admin -config config.yaml` works as it reads. The users commands knew only `--config` and otherwise set the password in a new, empty database while reporting success. The config flag may stand before or after the command, a config file that does not exist is refused, and every users command names the database it works on.
- A username created on the admin page, the command line or by a proxy sign-in is up to 64 letters, digits, spaces or `. _ - @ +`. It becomes a folder under `imports/`, so a name with a path in it could have pointed outside. Existing users keep their names.
- `/mcp` refuses oversized requests, the MotiveWave listener warns when it is reachable without a password, and with `server.external_url` set the cross-site check goes by that address alone.
- `config.example.yaml` no longer creates a journal for everyone the single sign-on lets through (`auto_provision: false`, the documented default). `ai.base_url` has no default any more: with `ai.enabled: true` it must be set.
- The Docker image has a healthcheck (`trading-journal healthcheck`), releases carry build provenance, and `make build` stamps the version.
- API and MCP: a filter value or date the server does not know is refused with a message that names it. The trades and journal lists used to drop it and answer with the whole log, so an assistant with a typo reviewed the wrong trades.
- API and MCP: every trade carries its planned target and the instrument's tick size. The MCP journal list can be read past its first page (`offset`) and understands today, yesterday and last. The tools say which id they need, and take `tradeId`, `entryId` or `strategyId` where they used to know only `id`.
- API numbers are rounded to cents, so no more `-58.000000000007276` in an assistant's review. The OpenAPI document matches what the server sends, nulls included, and a test keeps it so.
- The web app works from the keyboard: the first Tab offers to skip the navigation, the menu on a phone is a real button that opens, closes and returns the focus, every control shows where the focus is, and the command palette keeps it and gives it back. The palette also finds Digest, Levels and the Stop & target lab.
- Text and buttons are readable in both themes: links, the main buttons, hints, banners, picked tags and labels and the calendar's strong days reach the accessibility standard's contrast, and a test holds the colours to it.
- On a phone an open position is a labelled card (entry, stop, target, risk, unrealised P&L) where it was a jumble of numbers, the trade list shows the note icon again, and large P&L figures stay inside their cards.
- `g`, `n` and `b` in the trade sheet tag a trade's note at once, as documented; without a note they open the editor with the tag picked. The sheet's Back button shows only when there is something to go back to.
- A wrong address or a refused request shows a page with the reason and a way back, not one line of text. The sign-in page has no navigation around it.
- After an import the card says what to do next: confirm the new accounts, fill in the ticks of new instruments. Failures and the import log read as sentences. A ref that is taken, a file sent twice and a day that has not started say so too.
- The review language can be set when the in-app AI is off, because assistants connected over MCP use it.

### App

- Signing out now tells the journal to stop sending notifications to this phone.
- "Hide amounts until unlocked" now also covers notifications: the money in their text is masked, and the expanded card hides its numbers.
- Numbers grow with the text size set on the phone, and rows rearrange to fit.
- Trade prices show the right decimals for each instrument, and a trade's planned target shows beside its stop and risk.
- Money looks the same everywhere, as in the web app: 36871.95, not 36.871,95.
- Opening the app no longer claims the journal is out of reach while it is still connecting.
- A burst of fills is one refresh instead of many, which saves battery and data.
- The note, plan and balance editors ask before throwing away what you typed.
- The stop time in the day plan is picked from a clock.
- Cancelling Face ID leaves you at the Unlock button instead of asking again at once, and a pairing link opened while the app is locked waits for the unlock.
- The expanded notification no longer cuts off its title or shows Seen and Open twice.
- Accounts can be read offline without having opened them first, and an account that is not set up says where to confirm it.
- Pull down to refresh on every detail screen, larger buttons, and a light tap when a save, Seen or Accept went through.

## 2.30.1, 2026-12-13

### Server

- Accounts: Confirm all leaves retired accounts alone; it acknowledges only the rows the banner counts.
- The default opening balance from Settings now reaches every account the app creates: a TopstepX trades CSV that creates its account, the import page's account picker, and Clone, which books it like the New account form (the day before today) instead of on today. The anchor note calls the figure your default only when it is one.
- The balance fields on New account, Clone and Settings read the same way: `50,000` is accepted, `NaN` and `Inf` are refused.
- Confirming a row in the background updates the banner's count, plural and Confirm all button, and a hiccup while redrawing no longer re-posts an applied confirm. Creating or cloning an account refreshes open pages.

## 2.30.0, 2026-12-11

### Server

- Accounts: Confirm no longer throws the page to the bottom. The row is confirmed in the background and marked where it stands; it moves out of the "to confirm" group on the next visit. The banner gets a Confirm all button for every listed account that has its firm and type (the rest keep their flag), with the count in the flash.
- Settings gets a default opening balance for new accounts: an account a CSV import, a MotiveWave fill mail or the New account form creates starts with that balance (an eval's starting balance, say) instead of 0, booked on the day before its first fill as a normal anchor. The New account and Clone forms come prefilled with it; a typed value wins.

## 2.29.0, 2026-12-11

### Server

- The Gamma page gets a net GEX history chart under the profile: the whole-book net GEX as a line over the latest session or the last 5 sessions (every stored 5-minute row) and the last 20, 60, 120 or 250 sessions or everything the engine holds (one point per session, its close), with a zero line, the live repriced value as the last point, degraded rows hollowed out and a marker where the engine says the series is not comparable across a boundary (the feed switch of 2026-11-20). It reads the engine's new `/v1/history` endpoint (gex-engine update 013); an older engine answers 404 and the chart stays hidden.
- Built with Go 1.26.12 (net/http and mime/multipart fixes, GO-2026-7029 through GO-2026-7052), golang.org/x/net 0.64.0, go-smtp 0.25.1 (BDAT memory bound on the fill-mail listener) and a gomarkdown with the IsSafeURL panic fixed.

## 2.28.0, 2026-12-09

### Server

- Trade ids no longer change on every rebuild. A new fill, a CSV superseding mail fills or a reconcile edit replays the FIFO for that account and contract, and until now every trade of that contract came back under a new id: a note being written on a trade got "trade not found" at Save when a fill landed meanwhile, the trades page fell back to its "click to refresh" toast after every fill, and the phone app and MCP clients lost any trade id they held. The rebuilt trade now keeps the id of the trade the same fill opened before (entry time as the fallback when the fill itself was re-imported); only a genuinely new or re-paired trade gets a new id. Copy sets keep their id while their first member trade is the same.
- The MotiveWave fill address on Settings can be typed as well as generated: any plain address is accepted (lower-cased, refused when another user has it), so a trader whose relay feeds two instances, say production and a dev copy, gives both the same address and is named on both.
- The GEX banner condenses the engine's health report instead of relaying it word for word: exception wrappers and vendor URLs go, markets with the same fact are grouped ("fetch failed (403 Forbidden): NDX, QQQ, SPX, SPY"), ages read as hours or minutes. The engine's own words stay on the banner's hover title and in the debug log.
- Saving a note in the trade sheet opened from a row's journal icon works again. Since 2.14.0 the unfolded editor form carried the same marker as the icon, so the sheet's click handler took every click inside the editor, Save included, for an icon click, swallowed it and asked the server for a trade with no id ("Error 404"). Opening the sheet by clicking the row and pressing e was unaffected. The editor's unsaved draft for a trade without a note is now kept per trade instead of per page, so a draft typed on one trade is no longer offered on every other trade of the list.
- A set is journaled in its sheet, the way a trade is. "Journal this set" unfolds the same editor the trade sheet has (tag, strategy, mistakes, emotions, playbook checklist, the note) and Save re-renders the sheet with the note in place; the group note is created on the first save and an empty body deletes it. Before, the button left the sheet for the note's own page and saving landed on the journal feed, so getting back to the set meant finding it in the list again. "Open the group note" still opens the full page. ⌘S in a sheet saves the note when its editor is open; it used to submit the plan row above it.
- The GEX scrub slider follows the engine's real-time grid (engine update 011, v0.13.0): sessions from the feed switch on start at 09:40 ET and every session now ends on the 16:05 closing row, so the first rows of a live session and its close can be scrubbed to. The AI analysis of the first real-time session says that the flip's 1d change compares across a change of volatility source. Nothing else in the update needed a change: the new spot source and warning codes pass through as they are.

### App

- The Today widgets no longer show yesterday's P&L as today's until the app runs: on a quiet night the widget holds the last day's figure named by its weekday ("FRI 20 NOV", "Trade Log · Fri") until the hour picked in Settings → This phone → "Widgets start the new day at" (05:00 by default, in the journal's timezone), then shows a blank day with the open positions carried over and yesterday moved into the week strip. The flip is a timeline entry dated in advance, so it needs no app, push or network; a fill after midnight shows the real new day at once, as before.

## 2.27.0, 2026-11-20

### Server

- A MotiveWave Executions export that holds fills without an account imports the rest: MotiveWave writes such a fill with no Account cell at all, which shifted every column and failed the whole file with "unknown action" and a price in it. Those rows are now left out and counted, the import result and the sync log say how many and why (status "partial"), and a row short by more than one field is refused with the field count instead of a crash.
- A MotiveWave fill mail for an account the journal does not know creates the account, as a CSV import does, instead of leaving the fill in the archive until the first export: the owner is the user whose e-mail address the mail was sent to, or the only user. The new account is flagged for confirmation and Accounts lists it first with a "confirm" pill and a banner; Save confirms it. When the mail cannot name an owner (its recipient is no user's address and there are several users), the admin card on Accounts gets a "Create as mine" button on the row: one click creates the same account under the admin and imports the archived fills.
- Each user can generate their own MotiveWave fill address on Settings (`fills-<token>@<mw_email.address_domain>`, the domain from the config). Sent there, a fill mail for an unknown account names its owner without guessing. The "fills without a matching account" card on Accounts is now shown to every user, so the one who recognises an account can claim it; "Import them now" stays with admins. A fill sent to one user's address for another user's account stays with the account's owner and is noted on the card; `mw_email.strict_addresses` refuses such fills instead, listed on the card until the account moves or the recipient is fixed.
- A banner that describes the page (the email-fills card and the accounts-to-confirm banner on Accounts, the no-trades note on the Dashboard, the GEX and copy-reconcile notes) no longer turns into a toast and vanishes when the page is opened with a flash in the URL, as it did after "Create as mine".
- An account an import or a fill mail created is tinted on Accounts and its status cell is a Confirm button: one click acknowledges it (Save in Edit mode still does the same).
- A new account starts with a balance of 0 on the day before its first fill (the day before today for one created by hand) instead of no balance, so the row shows its P&L at once; adjust or delete the anchor on Accounts when the real balance is known.
- Accounts shows each account's last fill, and the Name, Balance and Last fill headers sort the list either way; accounts to confirm stay first and retired ones last.

## 2.26.0, 2026-11-16

### Server

- The Today API dates the drawdown: `equity.peakAt` says when the all-time high the gap is measured from was set.

### App

- The Equity card on Today reads "619 below the Mon 9 Nov peak" instead of a bare "drawdown -619", which read like a today figure. The gap is the combined closed P&L of every included account against its all-time high, as the Accounts and Analytics screens show it.

## 2.25.0, 2026-11-14

### Server

- Silver is priced: SI and micro silver SIL get a live quote on open positions (TopstepX contract SIE and SIL, Yahoo SI=F), so an open SIZ6 shows last, unrealized P&L and ticks to stop like gold does, and gets a chart. The MotiveWave mail parser also knows the two roots.
- Built with Go 1.26.11, which carries the net/http fix for GO-2026-6859.

### App

- Open positions name the account's firm beside the account, as the web does ("229042 · amp"): an account that was never renamed carries only the broker's reference, which for AMP is a bare number. The position row on Today, the position header and the legs of a copied decision all show it.

## 2.24.0, 2026-11-07

### Server

- AI reviews can be told how hard to think: Settings > AI gains an effort level (low to max, or
  the model's default) next to the model, sent to Anthropic models as `output_config.effort`;
  `ai.effort` does the same for the server default. Lower is faster and cheaper, which is the
  fix for reviews that take minutes on a model whose default is high. The model line under a
  review and the API preview name the effort, the debug usage log carries it, and the output
  budget doubles from high up so a long think cannot cut the review off. Other providers ignore
  the setting for now.
- Models by task difficulty: every AI call names its task, each task has a tier (quick for the
  open-position suggestion and the gamma explanation, standard for trade and group reviews and
  the plan draft, deep for day and week reviews, strategy work and the lab), and Settings > AI
  maps each tier to a model and effort of the user's provider. Blank keeps the main setting, so
  nothing changes until the trader opts in; the same model may serve every tier at different
  efforts. Model ids are checked against the key's list on save; a provider change drops them.
  The review's model line and the API preview show what each task ran at.

- The coach's "price went past the planned stop" check reads decisions, not trades: the copied
  legs of a set that went through the same stop are one finding, "MES on 4 accounts: ...", and
  so one nudge on the phone instead of one per account. Legs with different numbers name the
  worst one.
- The Gamma pages flag a stale futures basis: when the engine's futures conversion was paired
  more than four hours before the snapshot (the MotiveWave marks heartbeat stopped), the quality
  strip shows a STALE_BASIS pill naming the pairing time and age, and the footer dates the
  pairing. Found after two days on a Wednesday ratio with nothing on the page saying so.

## 2.23.4, 2026-11-02

### Server

- The MotiveWave mail listener's SMTP login can come from the environment:
  `TJ_MW_EMAIL_SMTP_USERNAME` and `TJ_MW_EMAIL_SMTP_PASSWORD` win over `mw_email.smtp_username`
  and `smtp_password` in the file, like the other secrets, so a committed config.yaml can
  leave them empty. The "set together" rule judges the values after the overrides.

### App (iOS)

- The connection state on Today ("live", "connecting", "offline since 9:41") sits under the
  date as the navigation bar's subtitle on iOS 26 and later. It used to be a leading toolbar
  item, which iOS 26 draws in a glass circle too small for the words and which looked like a
  button that did nothing. Settings keeps the line in its Connection row.

## 2.23.3, 2026-10-23

### Server

- The playbook checklist on a trade or group note shows only the selected strategy's rules
  again. Every strategy's list was visible at once since 2.14.1: the blocks of the other
  strategies were marked hidden, but the stylesheet's display rule beat the attribute.

## 2.23.2, 2026-10-22

### Server

- The coach card's "+ Overtraded" (and the other finding labels) now logs the label on the day
  note as yours in one click: the note is created when the day has none, the button turns into
  the label's pill and the note carries it. Before, the button opened the editor with the chip
  pre-checked and left the save to you; while "analyze this day" held the note, the editor was
  hidden, so the click looked like nothing happened. While a review holds the note the button
  shows disabled.

- The AI review no longer forces a strategy onto a trade. The method (now version 3) asked the
  model to pick the best fit and not to answer none when unsure, so a day traded outside every
  playbook's window came back tagged with the one active lane, window or not. It now names a
  strategy only when the trade meets the playbook's hard conditions (the market, the session
  window against the entry time, the entry trigger), never by elimination and never a playbook
  that calls itself dormant, automated or an overlay; the Strategy section says which condition
  the nearest one fails. The context carries each strategy's checklist, the list of those
  conditions, and a longer head of its playbook. The same rule reaches external agents through
  the method document and the assign_strategy tool. Reviews record `method=3`.

- An MCP agent can tell when its tool list is stale. Clients read the tool descriptions once,
  when the connector connects, so after a deploy an agent worked from the old schema (it still
  listed four image types after SVG arrived). `server_info` now carries the live `toolNames`,
  `imageTypes` and a note on what to do when they differ from the schema at hand; the
  instructions, the method document and the image field's own description say the same.

### App (iOS)

- Nudges on Today and on a calendar day have a Seen button. The swipe those cards offered
  opened but never closed, so a tap looked like it did nothing even though the nudge was
  marked; the Nudges list keeps its swipe as well.

- The Library on the phone. A Library button on the Journal tab lists the strategies with the
  first words of each playbook, the rule count and the last 90 days' trades, hit rate and net;
  a strategy opens to its playbook (markdown with its drawings), its checklist rules, the 90-day
  numbers with how often the checklist was ticked whole and what that was worth, and the recent
  notes filed under it. The strategy pill on a journal entry opens it; `tj://open/library` and
  `tj://open/strategy/N` deep-link. Reading only: the web and the MCP tools write.

## 2.23.1, 2026-10-22

### App (iOS)

- SVG attachments render. A drawing an agent put into a strategy (the server stores it
  sanitized) is drawn by WebKit with scripts off and nothing loaded from the network, sized by its
  own viewBox; tap for full screen, pinch to look closer. Before, an SVG showed "no image".

## 2.23.0, 2026-10-22

### Server

- Strategy and journal images are checked before they are stored: a raster image (PNG, JPEG,
  GIF, WebP) must decode whole, so a base64 stream that breaks halfway is refused with a message
  naming the image instead of being stored as a broken picture; the type is read from the bytes.
- SVG images are accepted, by the MCP tools, the REST writes and the uploads: a drawing an agent
  authors as text arrives exact. The document is rebuilt from an allowlist (shapes, text,
  gradients, patterns, clips, masks, markers, filters; no scripts, event handlers, external
  references, embedded images or animation) and served with a policy that forbids scripts and
  loads. The phone app does not render SVG attachments yet.
- Dollar amounts in notes render as written: the markdown renderer no longer treats `$...$` as
  an inline formula.
- An image in a note or a playbook fills the width of its column.

## 2.22.0, 2026-10-21

### Server

- Strategies can be written from outside the app: the MCP tools `create_strategy` and
  `update_strategy` (27 tools now) and their REST mirrors `POST /api/v1/strategies` and
  `PUT /api/v1/strategies/{id}` take the name, the playbook as markdown, the checklist rules and
  drawings or chart images inline as base64. An image is stored as the caller's attachment and
  lands in the playbook where the body refers to it by name, `![caption](name)`, or at the end.
  Update replaces the name, body or checklist it is given and appends the rest, so it is the one
  MCP tool that declares itself destructive and the client asks first. The strategy JSON now
  carries `checklist` and `archivedAt`. Strategy writes from the API bump live data.
- The Sets view of the trades page shows the Horizon column the Trades view has: a set's pill
  covers the decision from its first entry to its last exit across the accounts, and each
  account's leg underneath carries its own.
- Fixed: the Levels ladder's importance switch and source chips did nothing in a browser that had
  cached the previous `levels.js`. The script was the one static file referenced without the build
  version query, and release builds serve `/static` immutable for a year, so the browser kept
  running the 2.20.0 copy that predates the buttons. The tag now carries `{{assetVer}}` like every
  other script, and the route smoke test refuses a static script without it.

## 2.21.0, 2026-10-21

### Server

- The AI method lives in one place: `internal/aimethod` holds the skills the journal's models work
  by as data (the generic futures day-trader analyst, one skill per entry scope, the lesson and
  verdict contracts, the label vocabulary, a glossary of the evidence) and renders the review
  prompts from them, byte for byte what they were. Every review note's marker and every stored AI
  output now record the method version (`method=2`), so later rubric changes never blur comparisons.
- Reviews send less and read better: every bar is one string ("time open high low close") instead of
  seven lines of JSON, the session windows are trimmed to the prior session and the last hours, a
  note's earlier AI reviews and gamma block are no longer sent back as the trader's words (their
  count is), and a day's review receives the lessons its own trade reviews already drew and is
  asked to build on them. A trade review costs about half the input tokens it did.
- Prompt caching. A model call is now blocks with cache hints: the method (one block for every
  review scope, with the item's kind named in the user turn), the label vocabulary and the
  playbooks lead and are marked cacheable; the item follows. Anthropic gets `cache_control`
  breakpoints and reports the cached tokens; every OpenAI-compatible provider gets the same
  stable-first order for its own prefix caching. A day run's N+1 reviews now share one prefix.
  Usage (input, output, cached) is logged at debug level. xAI (Grok) joins the provider presets.
- The MCP server carries the method, so an agent needs no skill of its own: instructions at
  `initialize`, one prompt per mode (`review_day`, `review_entry`, `today`, `review_week`,
  `plan_day`), the method, the label vocabulary, the lessons and the playbooks as resources, and
  two tools (`get_review_method`, `list_lessons`; 25 in all). `server_info` reports the server
  version and timezone, the trader's review language, the marker and the method version;
  `append_note` records a trailing lesson line in the ledger; `prepare_day`'s note names the
  method. `GET /api/v1/ai/method` answers the same over REST. The `trading-journal-analyst` skill
  and its ChatGPT twin shrink to a pointer at the server.
- The trader profile: Settings > AI holds how the method applies to you (style, the evidence you
  weigh most in order, your markets, standing instructions). It rides as one cached block in every
  review and plan, sizes the evidence the app sends (bar windows by style, the gamma map briefed
  when gamma is not a focus), and reaches every connected agent (`server_info.profile`, the resource
  `trading-journal://profile`, the prompts, `get_review_method`) and the REST API (`/api/v1/me`
  `settings.aiProfile`, `/api/v1/ai/method`). A review can be asked for in another language once
  (`?lang=` in the app, `language` on the MCP prompts and `get_review_method`). `GET
  /api/v1/ai/preview/{id}` shows the request a review would send, block by block with what is
  cached and how big each part is, without calling a model.

- The day map reaches the AI: the plan draft reads each market's strongest zones, the expected
  range and the day type and takes its levels from the zones and the gamma map; the reviews of a
  trade, a group or a day and the levels suggestion on an open position get the map around the
  entry, with the nearest zones above and below, and are asked to judge the location of the entry,
  the exit and the stop against it.
- The chart's mark from the levels feed prices the open positions (dashboard, `/today`, the phone,
  the Session activity, the guardrail's through-stop check) whenever it is the most recent price
  known, within three minutes of the post; `priceSource` says `MotiveWave`. Older marks lose to a
  newer broker or vendor bar, as before.

### Web

- Levels: an importance switch (Strong / + Medium / All, by score) and source chips (bars, chart,
  gex) above the ladder, applied to the ladder, the charts and the table at once and remembered
  per user; the zones stay scored over every level.

## 2.20.0, 2026-10-20

### Server

- **Levels, the day map** (`/levels`, `/levels/{market}`): one set of reference levels per
  market and trading day for the markets traded in the last thirty days. The journal computes
  the structural map from its bar cache (prior day high, low and close, overnight and opening
  range, daily ATR(14) bands from the session's ETH or RTH anchor as the MotiveWave study
  draws them, floor and Camarilla pivots, prior week and month extremes, swing highs and lows
  on 30m to weekly bars, unfilled gaps, round numbers) and merges the gamma engine's walls;
  levels fold into scored zones; a day-type card reads the prior day (inside, outside, NR7,
  wide, strong or weak close, the gap, the overnight against the prior range) into a lean with
  its reasons. A ladder, the strongest zones, daily, weekly and intraday charts with the zones
  drawn, and one button that writes the zones into the day plan's levels. Scores rank, they do
  not forecast; each day's map is kept so a past day opens as it stood. Settings > Levels pins
  the markets to keep on the page besides the ones traded lately.
- `POST /api/v1/levels/{market}` takes the session map a MotiveWave chart posts (contract in
  `docs/api-handoff-002-levels-feed.md`: prior session, overnight, opening range, VWAP bands,
  volume profile, ATR bands and the mark); the newest post per market and day overlays the
  map with source `chart`. `GET /api/v1/levels/{market}?day=` and the MCP tool `get_levels`
  answer the merged map. The feed is shared across the instance's users, and the page refreshes
  its regions when a new post lands. New tables `level_feeds` and `level_maps`.

### Web

- The journal's trade tables (day, week and group notes) follow the Trades | Sets choice of the
  trade log. By set, a copy set is one row per decision with its accounts behind the toggle and
  the summary counts decisions ("Decisions · 5 in 25 trades", wins and losses per decision); by
  trade, every trade is its own row. The rows are the real copy sets, no longer a two-second
  guess at the fan-out.

## 2.19.0, 2026-10-19

### Server

- Push: a copied exit is one notification, not one per account. The closed-trade alert folds
  the legs of a copy set into the decision (`MES short ×5`, `5 accounts`, the summed net); a
  leg that lands a tick later re-tells the decision under the same collapse id, so the banner
  is replaced rather than stacked. The Session activity's trade alert folds the same way.
- Guardrail: "price is through your stop" is said once for the legs of a decision that share
  the stop, naming the accounts; a leg with a stop of its own is still said on its own
  ("no stop recorded" already spoke per decision).
- The Session activity's state carries each open leg's copy set (`set`, the legs' account ids)
  and the day per decision (`decisions`, `setWins`, `setLosses`, `openSets`); the legs are
  ordered by the decision with the most at stake and trimmed by whole sets (three decisions,
  twelve legs). `GET /today` gains `decisions` (count, wins, losses, open) and the coach report
  `decisionWins` / `decisionLosses`.

### Web

- The sets view of the trade log draws the price path glyph (heat, best seen, the exit) on the
  set's row too, averaged over the measured legs with the money summed; the tooltip says when
  some legs are not measured yet.
- Trades, sets view: the entry spread of a decision is shown to the cent. A leg's entry is a
  fill-weighted average, and the difference of two such averages printed its float noise
  (`±0.08333333333303017` for a twelfth of a point); the set detail's spread and tick count
  read from the same rounded value.

### App (iOS)

- "Trades grouped by set" now reaches the Lock Screen and the Dynamic Island, the Today widgets
  and Today's open positions: a copied decision's legs fold into one row (size and unrealised
  summed, the nearest stop, ×N), and the counts are decisions, their wins and losses and open
  decisions. Flipping the switch redraws the running activity and the widgets at once.
- An app lock, off by default: Settings > Privacy > Require Face ID (Touch ID, or the passcode
  when nothing is enrolled). The app asks when it comes back after the grace you pick
  (Immediately, 30 seconds, 1, 5, 15 minutes, 1 hour, 24 hours, or Until tomorrow, which asks
  once a day; 1 minute by default) and, unless "Lock on launch" is off, at every cold start;
  with it off, a cold start measures the grace from the last time the app went to the
  background. The passcode is the fallback, so the lock can never shut you out. In the app
  switcher the content is covered without a prompt. Turning the lock on or off takes one
  authentication. The device key and the server are untouched: this guards the unlocked phone
  in someone else's hand, nothing more.
- "Hide amounts until unlocked": money in the widgets, the Session Live Activity and the
  notification cards is redacted until the phone itself is unlocked. No prompt of its own.
- Journal notes render pipe tables (the GEX annotation's entry and exit columns) as a table
  instead of a run of bars, and drop the HTML comment the annotation carries for the machine,
  as the web does.

## 2.18.6, 2026-10-17

Documentation release; the server's behaviour is unchanged. The app is rebuilt as 2.18.6 with
no code change.

### Repository

- The README follows the shape of the author's other repositories: a hero banner, screenshots
  and a recording of a synthetic instance, Setup in five steps, why this journal and what it is
  not, a Features list that links into `docs/`, Scope and status, How it works with a diagram of
  the parts inside the binary and one of the tools around the journal (MotiveWave studies,
  mwrelay, gex-engine, oi-dashboard). The feature prose moved to `docs/features.md`,
  `data-sources.md`, `auth.md`, `ai.md`, `deploy.md` and `development.md`, corrected where it
  had gone stale.
- `scripts/demo/` boots a throwaway journal with twelve weeks of invented fills, notes and
  plans and takes the README images with Playwright, so they can be remade without anyone's
  real trades. `assets/brand/` holds the mark, the hero and the GitHub social preview with
  their HTML sources.
- CONTRIBUTING.md, SECURITY.md and an issue form; `API.md` lists all 21 MCP tools; the Docker
  image label says Apache-2.0.

## 2.18.5, 2026-10-17

### Server

- Journal filters: picking a tag, strategy, mistake or emotion now also lists the entries where
  the AI review suggests that value and the suggestion is still open (shown as the dashed chip).
  Untagged, Unassigned and None logged keep their plain meaning. The REST journal list follows.

### App (iOS)

- The phone keeps the journal's answers. When the server is out of reach (or the app starts
  without it), Today, Trades, Journal, Calendar, Accounts, the digest and every detail show the
  last known state with "Last known 09:12" over it instead of an error, and load again the
  moment the stream is back: the app notices the loss of reach on the first read that fails,
  not only when the stream's socket times out, and tries again the moment the network returns.
  Pull to refresh still asks the server. After each change of the
  data version the app quietly keeps what the screens will want: the month's calendar, the
  first page of trades and of the journal, the notes and trades of the last two weeks, the
  vocabularies, accounts, equity and the digest. Images (charts, attachments) are kept too.
  At most 150 MB on the phone, answers older than a month leave; Settings shows the size and
  clears it. Signing out forgets everything.
- A note, a day plan or a position plan whose save meets no answer is kept on the phone as a
  draft; the editor opens on it next time, says when it was kept, and offers to discard it.
  Nothing is replayed on its own: the save stays the trader's, with the journal's conflict
  checks.

## 2.18.4, 2026-10-16

The app is unchanged and stays at 2.18.2.

### Server

- Open positions on accounts hidden in Settings (not counted in the stats) now stay out of
  every view: the dashboard and trades-page cards, the sidebar badge, the positions API, Today
  on the phone with its unrealised P&L, the widgets and the Session activity, the AI
  position helpers and the open-position nudges. Before, the account's trades left the
  default lists but its open positions still showed and still added to the phone's open P&L.
- Settings keeps your place: a save far down the page (the guardrail switch, pairing a phone,
  an AI or broker setting) came back at the top of the page after every click. The page now
  returns to where you were; a new API key, shown once, still scrolls into view.

## 2.18.3, 2026-10-16

The first public release: the repository is open source under the Apache License 2.0 at
github.com/w4jnl/trading-journal. The app is unchanged and stays at 2.18.2.

### Server

- Saving which accounts count in the stats (Settings > visibility), retiring an account or
  changing its type now bumps the live version. Before, only a firm change did, so an open
  dashboard, calendar or phone screen kept the old aggregates until something else moved,
  while the phone's widgets, refreshed on their own clock, already showed the new ones.
- Open source: `LICENSE` (Apache 2.0), the fonts' OFL notices next to the web fonts, the test
  data and the iOS wire-test fixtures carry example accounts and placeholder text
  (`app/ios/scripts/scrub-fixtures.py` rewrites a capture), the third-party ProjectX API spec
  is gone.

## 2.18.2, 2026-10-16

### App (iOS), 2.18.2

- The first note on a day or a trade takes the strategy, the mistakes and the emotions, as the
  web app's note does; before, only a saved note's Edit screen had them.
- AI, for a user with a provider in the web app's Settings: Analyze on a note, on a trade
  without one and in the first-note sheet itself (an empty sheet asks for the note and its
  review in one go, a written one is saved first; the note shows the review running and its
  suggestions when it lands), the day
  run on a day's page with its progress and cancel, a stop and target for an open position to
  apply to the plan, and a draft of today's plan to take into the editor. Results arrive over
  the event stream; nothing polls.

### Server

- AI from the phone: `POST /ai/review` (a note by id or by its trade, set, day or week),
  the day run (`POST /ai/day/{date}`, `GET`/`DELETE /ai/day`), levels on an open position
  (`POST`/`DELETE /positions/{account}/{symbol}/levels`, `.../levels/apply`) and the day
  plan draft (`POST`/`DELETE /plan/{date}/draft`); `review` on the journal detail, `ai` on a
  position, `draft` on the plan, `ai.ready` on `/me`. Device key; 409 `ai-off` without a
  provider.
- The dashboard shows today's plan as its own card once it is written: the bias and limits,
  the levels, the notes, and the rules held or broken as the day's trades close, with a link to
  edit it. Before, the plan was one line under today's P&L, easy to miss before the first note.
- `DCA` joins the mistakes vocabulary, and every label carries a description of what its
  evidence looks like: the AI review reads them when it suggests labels, and
  `GET /journal/labels` returns them.

## 2.18.1, 2026-10-16

### App (iOS), 2.18.1

- The Session activity's clock: the session's hours in exchange time and the phone's, and the
  countdown to the close only while the session runs. Before the open it showed the session's
  length frozen, which read like a clock in Central time.

### Server

- `GET /today` `session.exchangeTz` and the Session activity's attributes carry the exchange's
  zone (`America/Chicago`).

## 2.18.0, 2026-10-16

### App (iOS), first build, 2.18.0

- Pairing by QR or code from the web app's Settings; a device key of its own.
- Today live over the server's event stream: P&L, open positions, the day plan's budget, the
  nudges, the cumulative line, equity. Trades with filters, trade detail with the chart,
  journal with markdown and images, the calendar as a heat month of trading days and a day view, accounts with the equity
  curve and drawdown, the weekly digest with the lessons.
- Writes: journal edit, delete, append and the first note on a trade or a day, photos as
  attachments, the AI review's suggestions accepted or dismissed, the day plan, the plan on an
  open position with the risk mirrored live, the trader's switches, balance anchors.
- Push: nudges the moment they happen with Seen and Open, closed trades with their chart and a
  dictated note, the expanded card with the live numbers, the settings mirrored to the server,
  the badge and the silent sync.
- The Session Live Activity in the Dynamic Island and on the Lock Screen, the Today widgets,
  the guardrail switch in Control Center.
- iPad: a sidebar and three columns for the trades and the journal; keyboard shortcuts.

### Server

- `GET /journal/{id}` lists the AI review's open `suggestions`; `POST /journal/{id}/suggestions`
  accepts or dismisses one (device key).

## 2.17.0, 2026-10-15

The API for a phone: pairing and device keys, journal writes, accounts and equity, today and
events, push and the Session activity. See the release notes.
