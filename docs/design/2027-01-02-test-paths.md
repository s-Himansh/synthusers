# Test paths in the dashboard and API

## What

People add, try, edit and delete test paths ("log in, then check out") from the dashboard or the API. Steps name fields and buttons by the words on the page, so no selectors are needed.

A test path is a `Journey` in the code.

## Why

Test paths can only be written in YAML today, with CSS selectors, followed by a restart. That shuts out people who don't code.

Opening this up needs three existing problems fixed. All were confirmed on a running daemon:

- `GET /api/targets` returns passwords in test paths and custom headers.
- The API accepts changes sent by other websites open in the same browser.
- Adding a site again with the same id replaces it and drops its test paths. YAML sites are saved this way on every start.

## Approaches

| Approach | Trade-off |
| --- | --- |
| **Words on the page (chosen)** | Readable, works across pages, survives most redesigns. Text must match the page; unclear cases need a selector. |
| Pick from a list of the page's fields | No typing mistakes. Listing page two means running the earlier steps for real on every edit. |
| Record with a browser extension | Easiest to use. A separate product to build and maintain. |

## How

Three pull requests, in this order.

### 1. Close the two security holes

- **Hide secrets.** Target responses blank all `fill` values and header values. Names stay visible.
- **Block other websites.** Wrap the dashboard handler in Go's `http.CrossOriginProtection`. Scripts and `curl` keep working.

### 2. Find things by their words

Two new ways to write a step, in YAML and the API:

```yaml
- fill: { label: "Password", value: "hunter2" }   # instead of selector
- click_text: "Sign in"                           # instead of click
```

Both runners follow the same rules:

- Text must match in full. Case and extra spaces don't matter.
- A field is found by its label, `aria-label` or placeholder.
- A button or link is found by its text, button value, `aria-label` or image description.
- Hidden elements are ignored. The HTTP runner only sees what the HTML marks as hidden.
- For a dropdown, the value can be the option's visible text.
- No match, or more than one, fails the step. The message lists what the page offers: `no field called "Pasword". This page has: Username, Password`.

Existing selector steps behave as before.

### 3. API and dashboard

**API**

| Request | Does |
| --- | --- |
| `GET /api/targets/{id}/journeys` | Lists paths, and whether each comes from the config or the dashboard. Shows values, except secret ones and all values from the config |
| `PUT /api/targets/{id}/journeys/{name}` | Adds or replaces a dashboard path |
| `DELETE /api/targets/{id}/journeys/{name}` | Deletes a dashboard path and resolves its open issue |
| `POST /api/targets/{id}/journeys/try` | Runs an unsaved path once and returns the result of each step |

**Saving**

- Dashboard paths are stored apart from the site, so a restart or re-adding the site can't drop them. Removing the site removes them.
- Each visit runs config paths first, then dashboard paths.
- Config paths are read-only in the dashboard. If both have the same name, the config one runs and the dashboard says so.
- Storage is an optional interface next to `Store`, like `targetGetter`, so other people's stores still compile. Without it, the API answers 501.
- Limits: 20 dashboard paths per site, 50 steps per path, 64 KB per request.

**Passwords**

- A value marked secret can be set or replaced but is never returned. It is always secret when the field's name mentions a password.
- Editing a path keeps a saved secret only if its step still names the same field. Otherwise it must be typed again.
- "Open page" steps must stay on the site's own address. If that address changes to another host, saved secrets are deleted and the path waits until they are typed again. This stops a saved password being sent to another site.
- If a site's own form puts the password in the page address, it can still show up in the live view and issues.
- Passwords are stored as plain text in Postgres, as today. The form advises using a test account.

**Try it**

- Runs that one path, as one visitor, with the site's rate limit. AutoFlow does not add its own paths.
- Creates no issue, visit record or alert.
- One try per site at a time, stopped after 2 minutes.
- The button says it submits forms for real.

**Dashboard**

Each site gets a "Test paths" button that opens its list and this form:

```
Name: Login works
1. Open page          /login                          [x]
2. Fill in            [Username]   with  [demo]       [x]
3. Fill in            [Password]   with  [••••••]     [x]
4. Click              [Sign in]                       [x]
5. Page should show   [Welcome back]                  [x]
[+ Add step]  [Try it]  [Save]
```

- "Advanced" on a step swaps the words for a selector.
- After a try, each step shows passed, failed with the reason, or not reached.
- The form warns when the site is set to "Explore only", because its paths won't run.
- It also says that every visitor runs every path, so a checkout path with 3 visitors places 3 orders per visit.
- Steps can be added, removed and reordered by keyboard.

## Not included

- A dashboard login. Anyone who can open it can run paths, so the README's advice to put an authenticating proxy in front stays.
- Recording, screenshots, or choosing from a list.
- Checkboxes, file uploads, iframes, CAPTCHAs and two-factor codes.
- Editing YAML paths from the dashboard.

## Done when

- Someone can add the demo shop's login path using only words, try it, save it, and see it pass on the next visit, over plain HTTP and in Chrome.
- The path is still there after a restart with Postgres. The in-memory store forgets it, as it does everything.
- No API response contains a saved secret or header value.
- A request from another website is refused.
- Existing YAML configs work unchanged.

## Left to the builder

File layout, the storage interface's name and table, how runners report each step, and exact wording in the form.
