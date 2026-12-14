// URL protocol handler: records the URL Windows hands it.
const fs = require('node:fs')
const path = require('node:path')
fs.appendFileSync(path.join(__dirname, 'received.txt'), process.argv[2] + '\n')
