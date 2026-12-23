// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import { readdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

// The landing page is src/pages/index.astro; everything under /docs is
// Starlight (src/content/docs/docs/**).
//
// SITE_URL and BASE_PATH let the same build serve from a sub-path, e.g.
// GitHub Pages at https://szydlovski.github.io/passify/ (see
// .github/workflows/pages.yml). Without them the site lives at the root.
const site = process.env.SITE_URL || undefined;
const base = (process.env.BASE_PATH || '/').replace(/\/?$/, '/');

// Docs link to each other as /docs/...; once built, prefix such root links
// with the base. (Astro 7's default Markdown processor takes no rehype
// plugins, so this rewrites the emitted HTML instead.)
function baseLinks() {
	return {
		name: 'base-links',
		hooks: {
			'astro:build:done': async ({ dir }) => {
				if (base === '/') return;
				const root = fileURLToPath(dir);
				// href="/x" but not "//host" or links that already carry the base.
				const rootLink = new RegExp(`(href|src)="/(?!/|${base.slice(1)})`, 'g');
				for (const f of await readdir(root, { recursive: true })) {
					if (!f.endsWith('.html')) continue;
					const path = join(root, f);
					const html = await readFile(path, 'utf8');
					const out = html.replace(rootLink, `$1="${base}`);
					if (out !== html) await writeFile(path, out);
				}
			},
		},
	};
}

export default defineConfig({
	site,
	base,
	integrations: [
		baseLinks(),
		starlight({
			title: 'Passify',
			description: 'A deploy platform for your own servers.',
			logo: { src: './src/assets/mark.svg', alt: 'Passify' },
			favicon: '/favicon.svg',
			social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/szydlovski/passify' }],
			customCss: ['./src/styles/docs.css'],
			editLink: { baseUrl: 'https://github.com/szydlovski/passify/edit/main/site/' },
			lastUpdated: false,
			sidebar: [
				{ label: 'Start here', items: [
					{ label: 'What is Passify', slug: 'docs' },
					{ label: 'Install on a server', slug: 'docs/install' },
					{ label: 'Your first deploy', slug: 'docs/first-deploy' },
					{ label: 'Core concepts', slug: 'docs/concepts' },
				] },
				{ label: 'Services', items: [
					{ label: 'Apps', slug: 'docs/services/apps' },
					{ label: 'Static sites', slug: 'docs/services/static-sites' },
					{ label: 'Databases', slug: 'docs/services/databases' },
					{ label: 'Upgrade a database', slug: 'docs/services/database-upgrades' },
					{ label: 'Compose stacks', slug: 'docs/services/compose' },
					{ label: 'Databases out of a stack', slug: 'docs/services/compose-databases' },
					{ label: 'Workers and cron jobs', slug: 'docs/services/workers-cron' },
					{ label: 'Buckets', slug: 'docs/services/buckets' },
					{ label: 'TCP ports', slug: 'docs/services/tcp-ports' },
				] },
				{ label: 'Configure', items: [
					{ label: 'Variables', slug: 'docs/variables' },
					{ label: 'Domains and HTTPS', slug: 'docs/domains' },
					{ label: 'Domain options', slug: 'docs/domain-options' },
					{ label: 'Environments and previews', slug: 'docs/previews' },
					{ label: 'Stack file (passify.json)', slug: 'docs/stack-file' },
					{ label: 'GitHub and Cloudflare', slug: 'docs/integrations' },
				] },
				{ label: 'Operate', items: [
					{ label: 'Backups and restore', slug: 'docs/backups' },
					{ label: 'Restore drills', slug: 'docs/restore-drills' },
					{ label: 'Try your NAS', slug: 'docs/try-your-nas' },
					{ label: 'Metrics, traffic and logs', slug: 'docs/observability' },
					{ label: 'Alerts and notifications', slug: 'docs/alerts' },
					{ label: 'More servers', slug: 'docs/multi-server' },
					{ label: 'Move with data', slug: 'docs/move-with-data' },
					{ label: 'Updates', slug: 'docs/updates' },
					{ label: 'Sign-in and security', slug: 'docs/security' },
					{ label: 'Appearance', slug: 'docs/appearance' },
				] },
				{ label: 'Tools', items: [
					{ label: 'CLI', slug: 'docs/cli' },
					{ label: 'MCP for agents', slug: 'docs/mcp' },
					{ label: 'HTTP API', slug: 'docs/api' },
					{ label: 'Spec reference', slug: 'docs/spec' },
				] },
			],
		}),
	],
});
