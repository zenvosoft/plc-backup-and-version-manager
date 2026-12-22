# PLC Backup and Version Manager

Keeps the programs of controllers, panels and drives, shows what changed between two versions block by
block, and compares each backup of a machine with the version that should run in it. A change that somebody
made at the machine at night is found with the next backup and needs a decision.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run
through its pages, forms and API with test data, and by unit tests for the file formats, the comparison, the
release rules, the backup folder and damaged files. The test programs were written by hand after the
published formats. It was not tested with exports of real projects or with real controllers. It has not been
used in production.

## Features

- **Comparison by meaning.** Rockwell L5X, PLCopen XML and text sources (SCL, AWL, ST) are split into
  routines, blocks, tags, modules and tasks. Export dates, positions in the drawing and rung numbers do not count,
  so an inserted rung is one change. ZIP archives are opened, and each file inside is compared.
- **Any other file** is stored safely and compared as equal or not equal.
- **The reference** is the version that should run. Every backup is compared with it: the same, an older
  version, or something nobody knows.
- **Decisions about differences:** take the change over as a new version, note that the reference was loaded again,
  or hand the change to the person who works on the program. A release that would silently remove
  a change found at the machine is refused.
- **Check-out:** everybody sees who works on a program, why and until when. Only that person can check in.
- **Release by a second person**, if the device asks for it, and a way back to an older version with a reason.
- **Three ways in:** the browser, a folder for each device for backup software and scripts, and a JSON API.
- **Restore sheet** with firmware, engineering software, spare part, contact, steps and fingerprints, as a page
  to print and as a ZIP file with the program.
- **Restore tests** with the time they took, and reminders for tests and memory batteries.
- **Stored files are checked** against their SHA-256 once a week. A damaged file is reported and never handed out.
- Dashboard by urgency, device list from CSV, filters, reports, CSV exports and a status address for monitoring.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later. There are no other dependencies.

    go run .

Open http://127.0.0.1:8044. On the first start, the console prints a setup code for creating the
administrator.

| Variable | Default | Purpose |
| --- | --- | --- |
| `ADDR` | `127.0.0.1:8044` | Address to listen on. Use `0.0.0.0:8044` to reach it from other computers |
| `DATA_DIR` | `data` | Folder for records and accounts |
| `FILES_DIR` | `data/files` | Folder for the program files, each stored once under its SHA-256 |
| `DROP_DIR` | `data/incoming` | Folder into which other programs put backups, with one folder for each device |
| `TLS_CERT`, `TLS_KEY` | empty | Certificate files for HTTPS |
| `COOKIE_SECURE` | empty | Set to `true` behind an HTTPS proxy |

Run the unit tests with `go test ./...`

## Set up

1. Add the devices, or load a list as CSV. Enter the firmware and the engineering software: without them a spare
   controller often refuses the program.
2. Read the program out of each machine and store it as the first backup.
3. Take the backup over as version 1 and let a controls engineer release it.
4. Let your backup software export into the folder of the device, or store backups by hand in the interval you set.
5. If a tool writes the time into each export, enter a regular expression for that text in the device.
6. Load one program into a spare part and record the time it took. Repeat that for each important device.

Export the source next to the project file. `.ACD` files and TIA Portal projects are binary, and many tools
change them with each save, so they cannot show what is different.

## Rules and formulas

- Confirmed = the last backup is the same as the reference **and** is not older than the interval of the device.
- After a release a device is not confirmed until a backup shows the new version. If the version
  was made from the last backup, that backup counts.
- Same program = the same blocks with the same text, after leaving out empty lines, spaces at the end of lines and the text that
  the device ignores. Identical = the same bytes.
- Values of tags in L5X files count only if the device says so, because they change while the machine runs.
- Next backup = last backup + interval. Restore test due = last passed test + interval.
- Showed the reference (report) = backups equal to the reference at that time ÷ all backups of the period.
- A new backup replaces an undecided earlier one. The earlier one stays in the list.
- Files of backups that show nothing new are deleted after 180 days, which you can change. The files of versions, of decided
  differences and of the last backup stay.
- Differences between lines are found with the algorithm of E. W. Myers (1986). Two blocks with more than 1,500 changed
  lines are shown as too different.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Dashboard | `/dashboard` | Viewer |
| Devices | `/devices` | Viewer |
| Backups | `/backups` | Viewer |
| Backup folder | `/folder` | Maintenance technician |
| Reports | `/reports` | Viewer |
| Settings | `/settings` | Controls engineer |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
| --- | --- |
| Viewer | Read everything, including the comparisons |
| Maintenance technician | Also store backups, check out, check in, download programs, record restore tests and battery changes |
| Controls engineer | Also manage devices and settings, release and reject versions, decide on differences |
| Administrator | Also manage users, API tokens, the audit trail and backups |

## API

An administrator creates tokens under "API tokens". Storing backups needs a token of a maintenance technician.

    BASE=http://127.0.0.1:8044/api/v1
    AUTH="Authorization: Bearer TOKEN"

    # store a backup; use "text" for sources and "base64" for binary files
    curl -X POST $BASE/backups -H "$AUTH" -d '{"device":"PRESS-1","at":"2026-12-22T05:00:00Z",
      "files":[{"name":"main.scl","text":"FUNCTION_BLOCK FB1 ..."}]}'
    # {"id":12,"result":"different","text":"Differs from version 4: 1 changed, 0 added, 0 removed", ...}

    # what should run in a machine, and the first of its files
    curl -H "$AUTH" "$BASE/reference?device=PRESS-1"
    curl -H "$AUTH" -o main.scl "$BASE/reference?device=PRESS-1&file=0"

    # devices with their state, and a summary for a monitoring system
    curl -H "$AUTH" "$BASE/devices?state=deviates"
    curl -H "$AUTH" "$BASE/status"

`result` is `same`, `first` (no reference yet), `older` (another version) or `different`. A request can have 10 MB. Put
larger files into the folder.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| POST | `/api/v1/backups` | Maintenance technician |
| GET | `/api/v1/devices` | Viewer |
| GET | `/api/v1/reference` | Maintenance technician |
| GET | `/api/v1/status` | Viewer |
<!-- /endpoints -->

## Limits

- It does not connect to controllers. The engineering software, your backup software or a person reads the program,
  and this application takes the file.
- It does not load programs into machines. "Loaded again" is a statement by a person until the next backup shows it.
- Siemens TIA Portal, STEP 7 project folders, ACD files and other binary formats are stored and compared as a whole only.
- Ladder and function block diagrams are compared as text, not drawn. In PLCopen XML, a new number of a block in a
  drawing can show up as a change.
- A comparison shows that two programs differ, not whether the machine is safe. It does not replace the
  validation of a safety program. The field for the safety signature is a note that you type in.
- It cannot find a change that was made and undone between two backups.
- Everybody who can sign in can read the comparisons, and so the source of the programs. Passwords inside project files
  are stored with them.
- The backup from the browser holds the records, not the program files. Copy the `FILES_DIR` folder, too, and keep a copy
  outside the plant network.
- The program sends no emails. Ask the status address from your monitoring system.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
