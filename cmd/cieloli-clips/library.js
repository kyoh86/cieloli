const search = document.getElementById('search');
if (search) {
  const cards = [...document.querySelectorAll('.tile')];
  const filters = [...document.querySelectorAll('[data-filter]')];
  let filter = 'all';

  function showMatches() {
    const query = search.value.trim().normalize('NFKC').toLowerCase();
    for (const card of cards) {
      const title = card.dataset.search.normalize('NFKC').toLowerCase();
      card.hidden = (filter !== 'all' && card.dataset.state !== filter) || !title.includes(query);
    }
    document.getElementById('empty').hidden = cards.some(card => !card.hidden);
  }

  for (const button of filters) {
    button.onclick = () => {
      filter = button.dataset.filter;
      for (const other of filters) other.setAttribute('aria-pressed', other === button);
      showMatches();
    };
  }
  search.oninput = showMatches;
}

const player = document.getElementById('reader-media');
if (player) {
  const line = document.getElementById('reader-line');
  document.addEventListener('click', event => {
    const button = event.target.closest('.listen');
    if (!button) return;
    player.currentTime = Number(button.dataset.ms) / 1000;
    line.textContent = button.parentElement.innerText;
    player.play().catch(() => { line.textContent = 'プレイヤーで再生してください。'; });
    player.scrollIntoView({block: 'nearest'});
  });
}

const selection = document.querySelector('button[value="selection"]');
if (selection) {
  selection.form.onchange = () => {
    for (const button of selection.form.querySelectorAll('button[data-running]')) {
      button.disabled = button.dataset.running === 'true' || !selection.form.querySelector('input:checked');
    }
  };
}
