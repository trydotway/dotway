#!/usr/bin/env node
'use strict';

const { run } = require('../lib/bootstrap');

run(process.argv.slice(2)).catch((error) => {
  const message = error && error.message ? error.message : String(error);
  console.error('Dotway bootstrap failed: ' + message);
  process.exitCode = 1;
});
