import { execSync } from 'node:child_process';

// The Passify release the site talks about, without a leading "v". CI sets
// PASSIFY_VERSION from the latest published release (.github/workflows/
// pages.yml); a local build falls back to the newest v* tag in the checkout.
// Empty when neither is known, and the page then leaves the version out.
function resolve(): string {
	const fromEnv = process.env.PASSIFY_VERSION?.trim();
	if (fromEnv) return fromEnv.replace(/^v/, '');
	try {
		return execSync("git describe --tags --abbrev=0 --match 'v[0-9]*'", { stdio: ['ignore', 'pipe', 'ignore'] })
			.toString()
			.trim()
			.replace(/^v/, '');
	} catch {
		return '';
	}
}

export const version = resolve();

export const releaseUrl = version
	? `https://github.com/szydlovski/passify/releases/tag/v${version}`
	: 'https://github.com/szydlovski/passify/releases';
