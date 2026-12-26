```text
██████╗  ██████╗ ████████╗██╗    ██╗ █████╗ ██╗   ██╗
██╔══██╗██╔═══██╗╚══██╔══╝██║    ██║██╔══██╗╚██╗ ██╔╝
██║  ██║██║   ██║   ██║   ██║ █╗ ██║███████║ ╚████╔╝
██║  ██║██║   ██║   ██║   ██║███╗██║██╔══██║  ╚██╔╝
██████╔╝╚██████╔╝   ██║   ╚███╔███╔╝██║  ██║   ██║
╚═════╝  ╚═════╝    ╚═╝    ╚══╝╚══╝ ╚═╝  ╚═╝   ╚═╝
```

Dotway lets the AI agents you choose work on your own computer: read and edit files, run commands, and see and control the screen.

## Start

```sh
npm install -g dotway
dotway up
```

`dotway up` opens the sign-in page, sets up a background Agent for your user account and connects it. It keeps running after you close the window and starts again when you sign in to the computer. On a Linux desktop without a browser it downloads Firefox for your user account. On a server without a screen it prints a link that you can open on your phone or computer.

Run `dotway up` again at any time. It updates Dotway, or says that you have the newest version.

Dotway runs on Windows, macOS and Linux, on x64 and arm64. You need Node.js 18 or newer to install it. The Agent itself is a native program and does not use Node.js.

## Commands

| Command | What it does |
|---|---|
| `dotway up` | Sign in if needed, update, run in the background and connect |
| `dotway down` | Turn off and stay off. The sign-in is kept |
| `dotway status` | Show the current state. Add `--json` for scripts |
| `dotway computer-use on` / `off` | Allow or block seeing and controlling the screen |
| `dotway activity` | Show what AI agents did on this computer |
| `dotway doctor` | Find problems and how to fix them |
| `dotway logs` | Show the Agent log |
| `dotway update` | Install the newest version |
| `dotway logout` | Sign this computer out |
| `dotway uninstall` | Remove the background Agent |
| `dotway run` | Stay in this window, for containers and other places without a service manager |

`dotway help` lists everything. The command line speaks English and Vietnamese. Set `DOTWAY_LANG=en` or `DOTWAY_LANG=vi` to choose.

## Good to know

- **You approve every computer.** A computer connects only after you confirm its code in the Dotway Portal, and you can revoke it there at any time.
- **Approving a computer gives broad access.** The AI agents you connect act with the rights of your user account: they can read and change your files, run commands, and see and control the screen. Approve only computers and agents you trust.
- **You can block the screen.** Computer Use is on after you approve a computer. `dotway computer-use off` turns it off at once. Only you can turn it on again, in the Portal: a command on the computer cannot.
- **Limit what agents can reach.** Use `dotway config` to set allowed folders and blocked commands.
- **Updates go back by themselves.** If a new version does not connect, `dotway update` starts the previous one again.
- **No install scripts and no dependencies.** npm installs one native program for your system from a `@trydotway/cli-…` package.
- **The App is optional.** If the Dotway App already runs the Agent on this computer, the command line controls that Agent and does not replace it.

## Remove

```sh
dotway uninstall --purge
npm uninstall -g dotway
```

`--purge` also signs the computer out and deletes its Dotway identity.

[trydotway.com](https://trydotway.com)
