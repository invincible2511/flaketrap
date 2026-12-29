import type { APIRoute } from 'astro';
import { pages, summary } from '../lib/pages';

export const GET: APIRoute = async ({ site }) => {
  const all = (await pages(site)).map((p) => `# ${p.title}\n\nSource: ${p.url}\n\n${p.description}\n\n${p.text}`);
  return new Response(`${summary}\n\n${all.join('\n\n---\n\n')}\n`);
};
