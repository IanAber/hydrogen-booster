// Adds the program's version number (GET /api/version - see version.go)
// as a small footer at the bottom of the page. Every page includes it
// the same way:
//   <script src="/version.js" defer></script>
(function () {
  fetch('/api/version')
    .then(res => (res.ok ? res.json() : null))
    .then(d => {
      if (!d || !d.version) return;
      const footer = document.createElement('footer');
      footer.className = 'app-version';
      footer.textContent = 'v' + d.version;
      footer.style.cssText =
        'flex-shrink:0; text-align:center; padding:12px 16px; font-size:11px;' +
        'color:#8b9aa5; letter-spacing:.04em; font-variant-numeric:tabular-nums;';
      document.body.appendChild(footer);
    })
    .catch(() => { /* no footer if the version can't be read */ });
})();
