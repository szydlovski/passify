// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

// The landing page is src/pages/index.astro; everything under /docs is
// Starlight (src/content/docs/docs/**).
export default defineConfig({
	integrations: [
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
					{ label: 'Compose stacks', slug: 'docs/services/compose' },
					{ label: 'Workers and cron jobs', slug: 'docs/services/workers-cron' },
					{ label: 'Buckets', slug: 'docs/services/buckets' },
					{ label: 'TCP ports', slug: 'docs/services/tcp-ports' },
				] },
				{ label: 'Configure', items: [
					{ label: 'Variables', slug: 'docs/variables' },
					{ label: 'Domains and HTTPS', slug: 'docs/domains' },
					{ label: 'Environments and previews', slug: 'docs/previews' },
					{ label: 'Stack file (passify.json)', slug: 'docs/stack-file' },
					{ label: 'GitHub and Cloudflare', slug: 'docs/integrations' },
				] },
				{ label: 'Operate', items: [
					{ label: 'Backups and restore', slug: 'docs/backups' },
					{ label: 'Restore drills', slug: 'docs/restore-drills' },
					{ label: 'Metrics, traffic and logs', slug: 'docs/observability' },
					{ label: 'Alerts and notifications', slug: 'docs/alerts' },
					{ label: 'More servers', slug: 'docs/multi-server' },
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
