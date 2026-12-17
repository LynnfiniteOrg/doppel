// Make a --code checkout with one supported Ghost configuration change, without editing Ghost.
// node scripts/plant-ghost-change.mjs <Ghost release directory> <new directory>
import { cpSync, existsSync, readFileSync, symlinkSync, writeFileSync } from 'node:fs';
import { basename, isAbsolute, join, relative, resolve } from 'node:path';

const app = resolve(process.argv[2]);
const destination = resolve(process.argv[3]);
if (existsSync(destination)) throw Error('destination already exists: ' + destination);
// On Windows a destination on another drive has no relative path: relative() returns it whole.
const fromApp = relative(app, destination);
if (!fromApp.startsWith('..') && !isAbsolute(fromApp)) throw Error('destination must be outside the source directory');
cpSync(app, destination, {recursive: true, filter: path =>
  !basename(path).startsWith('.doppel') && basename(path) !== 'node_modules'});
// Runs only read these installed dependencies; share them rather than reinstalling anything.
symlinkSync(join(app, 'node_modules'), join(destination, 'node_modules'), process.platform === 'win32' ? 'junction' : 'dir');
const file = join(destination, 'doppel.json');
const config = JSON.parse(readFileSync(file, 'utf8'));
config.env.privacy__useStructuredData = 'false';
writeFileSync(file, JSON.stringify(config, null, 2) + '\n');
console.log(JSON.stringify({code: destination, change: {privacy__useStructuredData: 'false'}}));
