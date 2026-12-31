import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLinksValidator from 'starlight-links-validator';

const site = 'https://invincible2511.github.io';
const repo = 'https://github.com/invincible2511/flaketrap';

export default defineConfig({
  site,
  base: '/flaketrap',
  trailingSlash: 'always',
  // Keep -- and quotes as typed; they are often part of a command.
  markdown: { smartypants: false },
  integrations: [
    starlight({
      title: 'flaketrap',
      logo: { light: './src/assets/logo-light.svg', dark: './src/assets/logo-dark.svg', alt: '' },
      description: 'Open source, self-hosted flaky test detection and quarantine for any CI and any test runner.',
      components: {
        SocialIcons: './src/components/SocialIcons.astro',
        EditLink: './src/components/EditLink.astro',
        SiteTitle: './src/components/SiteTitle.astro',
      },
      editLink: { baseUrl: `${repo}/edit/main/website/` },
      head: [
        { tag: 'meta', attrs: { property: 'og:image', content: `${site}/flaketrap/social.png` } },
        { tag: 'meta', attrs: { property: 'og:image:alt', content: 'flaketrap: find and quarantine flaky tests' } },
      ],
      plugins: [starlightLinksValidator()],
      sidebar: [
        {
          label: 'Start here',
          items: ['start/what-is-flaketrap', 'start/quick-start', 'start/import', 'start/without-a-server', { label: 'Download and install', slug: 'start/install' }],
        },
        {
          label: 'Connect your CI',
          items: ['ci/github-actions', 'ci/gitlab-ci', 'ci/buildkite', 'ci/circleci', 'ci/other-ci'],
        },
        {
          label: 'Set up your test runner',
          items: [
            'runners/go',
            'runners/pytest',
            'runners/jest',
            'runners/vitest',
            'runners/playwright',
            'runners/cypress',
            'runners/maven',
            'runners/gradle',
            'runners/rspec',
            'runners/dotnet',
            'runners/other',
          ],
        },
        {
          label: 'Tasks',
          items: ['tasks/quarantine', 'tasks/skip-tests', 'tasks/rerun', 'tasks/retries', 'tasks/reproduce', 'tasks/verify', 'tasks/costs', 'tasks/shared-errors', 'tasks/find-tests', 'tasks/ai-assistants', 'tasks/owners', 'tasks/notifications', 'tasks/pull-requests'],
        },
        {
          label: 'Run the server',
          items: ['server/deploy', 'server/postgres', 'server/tokens', 'server/operate', 'server/security', 'server/verify-releases'],
        },
        {
          label: 'Reference',
          items: ['reference/how-scoring-works', 'reference/cli', 'reference/action', 'reference/api'],
        },
        {
          label: 'Help',
          items: ['help/troubleshooting', 'help/faq', 'help/alternatives'],
        },
      ],
    }),
  ],
});
