import type { APIRoute } from 'astro';
import { pages, summary } from '../lib/pages';

// https://llmstxt.org: an overview of the documentation for AI tools.
export const GET: APIRoute = async ({ site }) => {
  const list = (await pages(site)).map((p) => `- [${p.title}](${p.url}): ${p.description}`);
  return new Response(`# flaketrap

> ${summary}

- Source code: https://github.com/invincible2511/flaketrap
- All of the documentation in one file: ${new URL('/flaketrap/llms-full.txt', site)}

## Documentation

${list.join('\n')}
`);
};
