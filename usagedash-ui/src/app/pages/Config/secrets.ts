import type { DiffLine } from './diff';

/** Keys whose values are credentials, matched against the key or any list parent. */
const SECRET_KEY = /(api-?keys?|secret|token|password|passwd|credential|authorization|cookie)/i;
const KEY_LINE = /^(\s*)(-\s+)?(["']?[\w.-]+["']?)\s*:\s*(.*)$/;
const ITEM_LINE = /^(\s*)-\s+(.+)$/;
/** The comment marker of a commented-out line, blanked so its YAML scans like live YAML. */
const COMMENT_MARKER = /^\s*#+/;
/** Key-shaped tokens are hidden wherever they appear, comments included. */
const TOKEN = /\b(?:sk|pk|rk|ghp|gho|github_pat|xox[abp])[-_][A-Za-z0-9_-]{16,}/;
/** The password in a URL's userinfo, e.g. `socks5://user:pass@host`. */
const URL_PASSWORD = /:\/\/[^\s/:]*:([^\s/]+)@/;

interface Scope {
  /** Indent of the secret key the following deeper lines may belong to; -1 when none. */
  indent: number;
  /** True when the key has an inline value, so every deeper line continues that value. */
  scalar: boolean;
}

/**
 * Line-based scan of YAML for credential values. Returns, per 0-based line index,
 * the column where the secret value starts (it runs to the end of the line).
 * Commented-out YAML is scanned the same way, with its own scope.
 */
export function findSecrets(lines: readonly string[]): Map<number, number> {
  const found = new Map<number, number>();
  const live: Scope = { indent: -1, scalar: false };
  const commented: Scope = { indent: -1, scalar: false };
  lines.forEach((raw, index) => {
    if (!raw.trim()) return;
    const mark = (column: number) => found.set(index, Math.min(column, found.get(index) ?? column));
    const token = TOKEN.exec(raw);
    if (token) mark(token.index);
    const password = URL_PASSWORD.exec(raw);
    if (password) mark(password.index + password[0].length - password[1].length - 1);

    const rawIndent = raw.length - raw.trimStart().length;
    // Inside a multiline value, a leading "#" is content rather than a comment.
    const isComment = COMMENT_MARKER.test(raw) && !(live.scalar && rawIndent > live.indent);
    const scope = isComment ? commented : live;
    if (!isComment) commented.indent = -1;
    // Blank the marker but keep the length, so columns match the original line.
    const text = isComment ? raw.replace(COMMENT_MARKER, (marker) => ' '.repeat(marker.length)) : raw;
    const trimmed = text.trimStart();
    if (!trimmed) return;
    const indent = text.length - trimmed.length;

    if (scope.indent >= 0) {
      const inside = indent > scope.indent || (!scope.scalar && indent === scope.indent && trimmed.startsWith('-'));
      if (!inside) {
        scope.indent = -1;
        scope.scalar = false;
      } else if (scope.scalar) {
        mark(indent);
        return;
      }
    }
    const key = KEY_LINE.exec(text);
    if (key) {
      const [, , dash = '', name, value] = key;
      if (!SECRET_KEY.test(name)) return;
      // A comment-only value is empty: the secret sits in the nested lines below.
      scope.scalar = value !== '' && !value.startsWith('#');
      scope.indent = indent + dash.length;
      if (scope.scalar) mark(text.length - value.length);
      return;
    }
    const item = ITEM_LINE.exec(text);
    // A commented-out item inside a live secret list is still a secret.
    if (scope.indent < 0 && !(isComment && item && live.indent >= 0)) return;
    mark(item ? text.length - item[2].length : indent);
  });
  return found;
}

/** Masks a diff line when either side marks it secret; unchanged lines can be secret only in the old text. */
export function diffMasker(before: string, after: string): (line: DiffLine) => string {
  const old = findSecrets(before.split('\n'));
  const next = findSecrets(after.split('\n'));
  return (line) => {
    const columns = [
      line.oldNo === undefined ? undefined : old.get(line.oldNo - 1),
      line.newNo === undefined ? undefined : next.get(line.newNo - 1),
    ].filter((column) => column !== undefined);
    return columns.length ? `${line.text.slice(0, Math.min(...columns))}••••••••` : line.text;
  };
}
