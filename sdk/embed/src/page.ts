// The page a join or watch link opens: the terminal, and nothing else.
import "./aw-terminal.js";

const terminal = document.createElement("aw-terminal");
terminal.setAttribute("url", location.href);
// The token has been read: take it out of the address bar and the history.
history.replaceState(null, "", location.pathname);
document.body.append(terminal);
