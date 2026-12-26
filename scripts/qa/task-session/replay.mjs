// Replays a game of a task session with the rules of chess.html, which share no
// code with the Agent. Every move has to name exactly one legal move, and the
// result has to agree.   node replay.mjs "1. e4 e5 2. … 0-1"
import fs from 'node:fs';
const page = fs.readFileSync(new URL('chess.html', import.meta.url), 'utf8');
const script = /<script>([\s\S]*?)<\/script>/.exec(page)[1];
const rules = script.slice(0, script.indexOf('function verdict'));
const r = new Function(rules + '; return { fresh, attacked, king, after, moves, any, white, name };')();
const words = process.argv[2].replace(/\d+\.(\.\.)?/g, ' ').trim().split(/\s+/);
const result = words.pop();
let g = r.fresh();
for (const [i, san] of words.entries()) {
  let from, to, promote;
  const castle = /^O-O(-O)?[+#]?$/.exec(san);
  if (castle) {
    from = r.king(g, g.w); to = from + (castle[1] ? -2 : 2);
    if (!r.moves(g, from).includes(to)) throw new Error(`move ${i + 1}, ${san}: not legal`);
  } else {
    const m = /^([KQRBN])?([a-h])?([1-8])?(x)?([a-h][1-8])(?:=([QRBN]))?[+#]?$/.exec(san);
    if (!m) throw new Error(`move ${i + 1}, ${san}: not readable`);
    const kind = (m[1] ?? 'P').toLowerCase();
    to = 'abcdefgh'.indexOf(m[5][0]) + (m[5][1] - 1) * 8;
    promote = (m[6] ?? 'Q').toLowerCase();
    const fits = g.board.flatMap((c, s) => c && r.white(c) === g.w && c.toLowerCase() === kind
      && (!m[2] || r.name(s)[0] === m[2]) && (!m[3] || r.name(s)[1] === m[3]) && r.moves(g, s).includes(to) ? [s] : []);
    if (fits.length !== 1) throw new Error(`move ${i + 1}, ${san}: ${fits.length} legal moves fit`);
    [from] = fits;
  }
  g = r.after(g, from, to, promote);
  const check = !!r.attacked(g, r.king(g, g.w), !g.w), stuck = !r.any(g);
  if (/[+#]$/.test(san) !== check || san.endsWith('#') !== (check && stuck)) throw new Error(`move ${i + 1}, ${san}: check or mate does not agree`);
}
const check = !!r.attacked(g, r.king(g, g.w), !g.w), stuck = !r.any(g);
const says = stuck ? (check ? (g.w ? '0-1' : '1-0') : '1/2-1/2') : 'no end by mate or stalemate';
console.log(`${words.length} half-moves, all legal; ${stuck ? (check ? 'mate' : 'stalemate') : 'play could go on'}: ${says}; the session says ${result}`);
process.exit(stuck && says !== result ? 1 : 0);
