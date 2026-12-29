import { getCollection } from 'astro:content';

// The order of the sidebar; other pages come last.
const order = ['index', 'start', 'ci', 'runners', 'tasks', 'server', 'reference', 'help'];
const rank = (id: string) => (order.indexOf(id.split('/')[0]) + order.length + 1) % (order.length + 1);

export const summary =
  'flaketrap is an open source (Apache-2.0), self-hosted tool that detects flaky tests from the JUnit XML reports of any test runner and quarantines them, so that they stop breaking builds in any CI. It is one Go binary with a web UI, a command line, an HTTP API and a GitHub Action, and stores its data in SQLite or PostgreSQL.';

// Turns the components of MDX pages into Markdown.
function plain(body: string, site: URL | undefined) {
  return body
    .replace(/^import .*\n/gm, '')
    .replace(/<LinkCard title="([^"]*)" href="([^"]*)" description="([^"]*)" \/>/g, '- [$1]($2): $3')
    .replace(/<LinkButton href="([^"]*)"[^>]*>(.*?)<\/LinkButton>/g, '- [$2]($1)')
    .replace(/<Card title="([^"]*)"[^>]*>/g, '**$1**\n')
    .replace(/^\s*<\/?[A-Z][^>]*>\s*$/gm, '')
    .replace(/^[ \t]+(?=\*\*|- \[)/gm, '')
    .replace(/\]\(\//g, `](${new URL('/', site)}`)
    .replace(/\n{3,}/g, '\n\n')
    .trim();
}

export async function pages(site: URL | undefined) {
  const docs = await getCollection('docs', ({ id }) => id !== '404');
  return docs
    .sort((a, b) => rank(a.id) - rank(b.id) || a.id.localeCompare(b.id))
    .map(({ id, data, body = '' }) => ({
      title: data.title,
      description: data.description,
      url: new URL(id === 'index' ? '/flaketrap/' : `/flaketrap/${id}/`, site).href,
      text: plain(body, site),
    }));
}
