// Whom a message tags. The chat highlights by the same rule, so what is
// highlighted there is what gets the message.
import { Lexer, type Token, type Tokens } from 'marked';

/** @mentions ("@Worker 2"), #channels and #12, a message's number, inside plain text. */
export const CHAT_WORDS = /(?<![\w@])@([A-Za-z][\w-]*(?: \d+\b)?)|(?<![\w&#/])#([a-z0-9][a-z0-9-]*)/g;

/** The plain text in a message: no code, and nothing in a link or a picture's name. */
const texts = (tokens: Token[]): string[] => tokens.flatMap(token => {
  const t = token as Tokens.Generic;
  if (t.type === 'link' || t.type === 'image') return [];
  const inner: Token[] = [t.tokens, t.items, t.header, t.rows?.flat()].flatMap(x => x ?? []);
  return inner.length ? texts(inner) : t.type === 'text' ? [t.text] : [];
});

const bare = (name: string) => name.toLowerCase().replace(/\s/g, '');

/** The members that a text tags, each once and in the order of the text. */
export function mentioned<T extends { name: string }>(text: string, members: T[]): T[] {
  const named = (name: string) => members.find(m => bare(m.name) === bare(name));
  const tagged = texts(Lexer.lex(text, { gfm: true, breaks: true })).flatMap(x => [...x.matchAll(CHAT_WORDS)])
    .map(([, name]) => name && (named(name) ?? named(name.replace(/ \d+$/, '')))); // "@Lead 2 things are wrong"
  return [...new Set(tagged.filter(m => typeof m === 'object'))];
}

/** A `/command` without the tags in front of it, and without those right behind it or at its end when it has no
 *  others, which belong to a sentence. Any other text stays as it is. */
export function withoutTags(text: string, members: { name: string }[]): string {
  const tag = `@(?:${members.map(m => m.name.replace(' ', '\\s*')).join('|')})\\b`;
  const command = text.replace(new RegExp(`^(?:${tag}[\\s,]*)+(?<=\\s)(?=/)`, 'i'), '');
  if (!command.startsWith('/')) return text;
  const behind = command.replace(new RegExp(`^(/\\S+)\\s+(?:${tag}[\\s,]*)+`, 'i'), '$1 ').trim();
  const end = command.replace(new RegExp(`(?:[\\s,]+${tag})+$`, 'i'), '');
  return [behind, end].find(rest => !mentioned(rest, members).length) ?? command;
}
