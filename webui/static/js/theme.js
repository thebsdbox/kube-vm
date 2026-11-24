(function () {
  try {
    var theme = localStorage.getItem('kubevm_web_theme');
    document.documentElement.setAttribute('data-theme', theme === 'light' ? 'light' : 'dark');
  } catch (_) {}
})();
