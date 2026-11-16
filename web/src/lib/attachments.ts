// A prompt with a file in it becomes one text part on the way to the model: the body
// the engine read from the attachment is inlined between markers, because a message is
// written to the event log once and re-read on every request, and the model has to be
// given the document itself rather than a promise that somebody will open it.
//
// This is the other half — taking the markers back out so the transcript can show a
// file rather than its whole body. It is a presentation job, and doing it here means
// conversations recorded before the markers existed render the same way as new ones.

export type AttachmentChip = {
  name: string;
  path: string;
  body: string;
};

const MARKERS = /<attachment([^>]*)>([\s\S]*?)<\/attachment>|<image([^>]*)\/>/g;
const ATTRS = /(\w+)="((?:[^"\\]|\\.)*)"/g;

// splitAttachments pulls the attachment markers out of one user text part. What is
// returned is what the user wrote and what they handed along, separately.
export function splitAttachments(text: string): { text: string; chips: AttachmentChip[] } {
  const chips: AttachmentChip[] = [];
  const re = new RegExp(MARKERS.source, "g");
  let out = "";
  let at = 0;
  let consumed = false;
  let hit: RegExpExecArray | null;
  while ((hit = re.exec(text)) !== null) {
    const attrs = hit[1] !== undefined ? hit[1] : hit[3];
    // An image that failed to attach is the only record of the failure, and a marker
    // the engine could not keep out of the prompt should not be kept out of the
    // screen either.
    if (hit[1] === undefined && /could not/.test(attrs || "")) {
      continue;
    }
    out += text.slice(at, hit.index);
    at = re.lastIndex;
    consumed = true;
    // A picture needs no chip: the message carries it as a file part of its own, which
    // is drawn as the thumbnail. The marker was only ever addressed to the model.
    if (hit[1] === undefined) {
      continue;
    }
    const named = readAttrs(attrs || "");
    chips.push({ name: named.name, path: named.path, body: (hit[2] || "").replace(/^\n/, "").replace(/\n$/, "") });
  }
  out += text.slice(at);
  if (!consumed) {
    // Nothing was taken out, so nothing is reformatted: a prompt without an attachment
    // renders exactly as it was written.
    return { text, chips };
  }
  // Markers always arrive with a blank line in front of them, so removing them leaves
  // the gaps they sat in.
  return { text: out.replace(/\n{3,}/g, "\n\n").replace(/^\s+|\s+$/g, ""), chips };
}

function readAttrs(attrs: string): { name: string; path: string } {
  const found: Record<string, string> = {};
  for (const m of attrs.matchAll(new RegExp(ATTRS.source, "g"))) {
    found[m[1]] = unquote(m[2]);
  }
  return { name: found.name || "", path: found.path || "" };
}

// unquote reads back what Go's %q wrote. An escape it does not know is left as the
// text that is already there rather than guessed at: a name that renders with a
// backslash in it is a cosmetic miss, and a chip that throws is a message lost.
function unquote(raw: string): string {
  let out = "";
  for (let i = 0; i < raw.length; i++) {
    const c = raw[i];
    if (c !== "\\" || i + 1 >= raw.length) {
      out += c;
      continue;
    }
    const next = raw[++i];
    switch (next) {
      case "n":
        out += "\n";
        break;
      case "r":
        out += "\r";
        break;
      case "t":
        out += "\t";
        break;
      case "u":
      case "x": {
        const width = next === "u" ? 4 : 2;
        const hex = raw.slice(i + 1, i + 1 + width);
        if (hex.length === width && /^[0-9a-fA-F]+$/.test(hex)) {
          out += String.fromCharCode(parseInt(hex, 16));
          i += width;
        } else {
          out += next;
        }
        break;
      }
      default:
        out += next;
    }
  }
  return out;
}
