/* eslint-disable */
let data = '';
process.stdin.on('data', chunk => data += chunk);
process.stdin.on('end', () => {
  const results = JSON.parse(data);
  let total = 0;
  for (const r of results) {
    if (!r.filePath.endsWith('.vue')) continue;
    const warnings = r.messages.filter(m => m.severity === 1 && m.ruleId === '@typescript-eslint/no-explicit-any');
    if (warnings.length > 0) {
      total += warnings.length;
      console.log(warnings.length + ' ' + r.filePath);
      for (const w of warnings) {
        console.log('  line ' + w.line + ': ' + w.message);
      }
    }
  }
  console.log('TOTAL: ' + total);
});
