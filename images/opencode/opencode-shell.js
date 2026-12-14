// agent-workspace's checked shell for OpenCode (RFC 0028). When a session
// checks its commands, OpenCode's own bash tool is denied and this plugin
// gives it one tool, shell, which runs `aw-tool run-command`: the command
// is asked about first, and runs only when the session's service says so.
// If this file fails to load, OpenCode has no shell at all.
import { spawn } from "node:child_process"

const service = process.env.AW_COMMANDS_CHECK ?? ""

// run asks aw-tool to check and run command in cwd, and answers its result:
// {ran, reason, output, exit}. Stopping the call stops the command.
function run(command, cwd, signal) {
  return new Promise((resolve) => {
    const child = spawn("aw-tool", ["run-command", service], { stdio: ["pipe", "pipe", "inherit"] })
    let out = ""
    child.stdout.setEncoding("utf8")
    child.stdout.on("data", (chunk) => (out += chunk))
    const stop = () => child.kill("SIGTERM")
    signal?.addEventListener("abort", stop, { once: true })
    child.on("error", (err) => resolve({ ran: false, reason: "the shell could not start: " + err.message }))
    child.on("close", () => {
      signal?.removeEventListener("abort", stop)
      try {
        resolve(JSON.parse(out))
      } catch {
        resolve({ ran: false, reason: "the shell gave no answer" })
      }
    })
    child.stdin.end(JSON.stringify({ command, cwd }))
  })
}

export const AgentWorkspaceShell = async ({ directory }) => ({
  tool: {
    shell: {
      description:
        "Run a shell command with bash. Each command is checked before it runs: it may be refused, " +
        "with the reason, or held until a person decides. The output is stdout and stderr together, " +
        "at most its last 64 KB. It runs in the project folder unless the command changes folder; " +
        "nothing carries over between commands.",
      // Plain JSON Schema: OpenCode accepts it for a plugin's tool, so the
      // plugin needs no package of its own.
      args: { command: { type: "string", description: "The command to run" } },
      async execute(args, ctx) {
        const result = await run(String(args.command ?? ""), ctx.directory || directory, ctx.abort)
        if (!result.ran) return { title: "refused", output: "The command did not run: " + result.reason }
        const status = result.exit === 0 ? "" : `\n(exit status ${result.exit})`
        return { title: `exit ${result.exit}`, output: result.output + status, metadata: { exit: result.exit } }
      },
    },
  },
  // OpenCode's own shell is denied in the session's settings; should a call
  // reach it anyway, it does not run.
  "tool.execute.before": async (input) => {
    if (input.tool === "bash") throw new Error("bash is turned off in this session: use the shell tool")
  },
})
