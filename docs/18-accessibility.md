# Accessibility

Week 7 of [the plan](00-project-plan.md) asks for WCAG 2.1 AA, which
[docs/08](08-capabilities.md) makes a Must: everything from the keyboard, and with a
screen reader.

```bash
PLAYWRIGHT_CHANNEL=chrome pnpm --filter @earshot/web e2e:access
```

It goes through every page as somebody without a mouse, in both themes, and clicks
nothing. What it looks for on each: what axe finds, a name of its own in the title, a
focus that can be seen, is not cut off and has nothing over it, and no scrolling sideways
at 320 pixels, which is a window of 1280 magnified four times. `e2e:upload` does the same
to the page where moderators review.

## What it found

| | Before | Now |
|---|---|---|
| Links drawn as buttons | A button inside a link: two stops for one thing | One |
| Titles | “Earshot” on every page | Which page, then Earshot |
| The focus | Lost when its button went away or was switched off, cut off in tables, under the player going back | Goes to what is next. A button that is busy says so and stays (`busy`, not `disabled`) |
| Hints and errors of a field | Beside it | Read out with it |
| A new track in a room, a lost connection | Seen | Said as well |
| The sound in a room | As loud as the system | Mute and volume, kept for the next time. Not on an iPhone, which does not let a page do it |
| The player, magnified | All there was to see | Scrolls away when the window is low |
| Gold on a raised ground, by day | 4.49 to 1 | 4.5 or more |
| Edges of a field | 3 to 1 in neither theme | `border.control`, 3 to 1 in both |

Contrast is no longer looked at by anybody: the token build works it out and fails
(`packages/tokens/build.mjs`).

## Not done

- **Nobody has listened to it.** axe finds some of what can be wrong, and what the
  suite checks is what a screen reader is given, not what it makes of it. It is to be gone
  through with NVDA and with VoiceOver, on a phone too: sign in, play, join a room, chat.
  How often a room speaks up is the first thing to listen for.
- **Nobody who needs it has used it.**
- Shortcuts, media keys and the lock screen.
