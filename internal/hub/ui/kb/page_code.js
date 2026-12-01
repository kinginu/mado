// Minimal highlighting of code blocks for a handful of languages: comments, strings,
// numbers and keywords become spans with fixed classes. The text is only split, never
// interpreted as markup; an unknown language returns the text unchanged.
import { h } from "../lib.js";

const C_KW = "auto break case char const continue default do double else enum extern float for goto if inline int long register restrict return short signed sizeof static struct switch typedef union unsigned void volatile while bool true false NULL";
const CPP_KW = C_KW + " class namespace template typename public private protected virtual override new delete this using nullptr constexpr noexcept operator friend try catch throw std vector atomic mutex thread";
/** @type {Record<string, {kw: string, line: string[], block?: [string, string], quotes: string, word?: RegExp}>} */
const SPECS = {
  c: { kw: C_KW + " __global__ __shared__ __device__ __syncthreads", line: ["//"], block: ["/*", "*/"], quotes: "\"'" },
  cpp: { kw: CPP_KW + " __global__ __shared__ __device__ __syncthreads", line: ["//"], block: ["/*", "*/"], quotes: "\"'" },
  go: { kw: "break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false", line: ["//"], block: ["/*", "*/"], quotes: "\"'`" },
  python: { kw: "and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield None True False", line: ["#"], quotes: "\"'" },
  js: { kw: "async await break case catch class const continue default delete do else export extends finally for function if import in instanceof let new of return switch this throw try typeof var void while yield null undefined true false", line: ["//"], block: ["/*", "*/"], quotes: "\"'`" },
  sh: { kw: "if then else elif fi for while until do done case esac function in return export local echo cd exit", line: ["#"], quotes: "\"'" },
  asm: { kw: "mov movl movq add addl sub subl mul imul div idiv inc dec cmp test jmp je jne jz jnz jl jle jg jge call ret push pop lea and or xor not shl shr nop lock xchg cmpxchg loop", line: [";", "#"], quotes: "\"'", word: /^[A-Za-z_.][\w.]*/ },
  ptx: { kw: "ld st add sub mul mad fma mov setp bra ret bar sync shared global local param reg pred u32 u64 s32 s64 f32 f64 b32 b64 entry func visible version target address_size", line: ["//"], block: ["/*", "*/"], quotes: "\"", word: /^[A-Za-z_.%$][\w.$]*/ },
};
const ALIASES = /** @type {Record<string, string>} */ ({
  c: "c", h: "c", "c++": "cpp", cpp: "cpp", cc: "cpp", cxx: "cpp", hpp: "cpp", cuda: "cpp", cu: "cpp", go: "go", golang: "go",
  python: "python", py: "python", js: "js", javascript: "js", ts: "js", typescript: "js", mjs: "js",
  sh: "sh", bash: "sh", shell: "sh", zsh: "sh", console: "sh", asm: "asm", x86asm: "asm", nasm: "asm", masm: "asm", assembler: "asm", ptx: "ptx",
});
const sets = new Map();

/** The spans of `text` in language `lang` (a string when the language is not known). */
export function highlight(/** @type {string} */ text, /** @type {string} */ lang) {
  const key = ALIASES[lang.toLowerCase()];
  const spec = key && SPECS[key];
  if (!spec || text.length > 200000) return text;
  // assembly folds case and reads the first part of a dotted mnemonic (ld.global.f32)
  const fold = key === "asm" || key === "ptx";
  if (!sets.has(key)) sets.set(key, new Set(spec.kw.split(" ").map((w) => (fold ? w.toLowerCase() : w))));
  const kw = sets.get(key), word = spec.word || /^[A-Za-z_]\w*/;
  const isKw = (/** @type {string} */ w) => (fold ? kw.has(w.toLowerCase().replace(/^[.%]+/, "").split(".")[0]) : kw.has(w));
  const out = [];
  let plain = "";
  const push = (/** @type {string} */ cls, /** @type {string} */ s) => {
    if (plain) { out.push(plain); plain = ""; }
    out.push(h("span", { class: "pg-tk-" + cls }, s));
  };
  let i = 0;
  while (i < text.length) {
    const rest = text.slice(i, i + 2);
    const lc = spec.line.find((p) => text.startsWith(p, i));
    if (lc) {
      const end = text.indexOf("\n", i);
      const j = end < 0 ? text.length : end;
      push("com", text.slice(i, j)); i = j; continue;
    }
    if (spec.block && rest === spec.block[0]) {
      const end = text.indexOf(spec.block[1], i + 2);
      const j = end < 0 ? text.length : end + 2;
      push("com", text.slice(i, j)); i = j; continue;
    }
    const ch = text[i];
    if (spec.quotes.includes(ch)) {
      let j = i + 1;
      while (j < text.length && text[j] !== ch && text[j] !== "\n") j += text[j] === "\\" ? 2 : 1;
      j = Math.min(text.length, j + 1);
      push("str", text.slice(i, j)); i = j; continue;
    }
    const tail = text.slice(i, i + 64);
    let m;
    if ((m = /^(?:0[xX][\da-fA-F]+|\d+\.?\d*(?:[eE][-+]?\d+)?)[uUlLfF]*/.exec(tail)) && !/\w/.test(text[i - 1] || "")) {
      push("num", m[0]); i += m[0].length; continue;
    }
    if ((m = word.exec(text.slice(i, i + 256)))) {
      const w = m[0];
      if (isKw(w)) push("kw", w);
      else plain += w;
      i += w.length; continue;
    }
    plain += ch; i++;
  }
  if (plain) out.push(plain);
  return out;
}
