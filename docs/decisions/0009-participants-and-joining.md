# ADR 0009: Participants are opaque; applications deliver joins

- **Status:** Accepted
- **Date:** 2026-09-28

## Context

An application built on Agent Workspace already has its own users, sign-in and ways to
contact them. If the platform also stored names and emails and sent invitations, it would
duplicate the application's job and take on personal-data obligations for people it has no
relationship with.

## Decision

1. **No participant personal data.** Applications identify participants with opaque IDs
   they choose (e.g. `user_4821`). The platform stores no names or email addresses.
2. **The platform never contacts participants.** Creating a session returns a join token,
   a hosted join URL and an SSH code. The application delivers them through its own channels.
3. **Two SDKs.**
   - **Server SDK**, secret API key, server-side only: templates, sessions, revoke, events,
     timelines, usage, webhook verification.
   - **Client/embed SDK**, join token only: renders the live terminal inside the
     application's own page. A join token works once, for one session, and expires quickly.
     A leaked token can't create sessions or spend money.
4. **Three ways to join:** embedded terminal (default), hosted join link, SSH with a
   one-time code.

## Consequences

- Personal-data handling (retention, deletion requests) stays with the application that
  collected the data.
- Session records reference opaque IDs only, so they can be retained and analysed with fewer
  privacy constraints.
- Applications must do a little more work (deliver links, map IDs to their users), which
  they already do for everything else.
