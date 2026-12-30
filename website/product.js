'use strict';

const all = (selector, root = document) => [...root.querySelectorAll(selector)];
const byId = (id) => document.getElementById(id);

function make(tag, className, text) {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (text !== undefined) element.textContent = text;
  return element;
}

function press(buttons, chosen) {
  for (const button of buttons) button.setAttribute('aria-pressed', String(button === chosen));
}

// Results: every number and name shown comes from results-data.js.

const WAYS = [['direct', 'Direct'], ['pneumatube', 'Pneumatube']];
const METRICS = [
  { key: 'tokens', title: 'Input tokens per question', best: Math.min },
  { key: 'seconds', title: 'Seconds per question', best: Math.min },
  { key: 'right', title: 'Right answers', best: Math.max },
];

const hasMetric = (value) => Number.isFinite(value) && value >= 0;

function tokenPhrase(direct, pneumatube) {
  if (!hasMetric(direct) || !hasMetric(pneumatube)) return null;
  if (direct === pneumatube) return 'the same number of';
  if (direct === 0) return 'more';
  const direction = pneumatube > direct ? 'more' : 'fewer';
  const change = (Math.abs(pneumatube - direct) / direct) * 100;
  if (!Number.isFinite(change)) return direction;
  if (change < 1) return `less than 1% ${direction}`;
  return `${Math.round(change)}% ${direction}`;
}

function timePhrase(direct, pneumatube) {
  if (!hasMetric(direct) || !hasMetric(pneumatube)) return 'Time comparison unavailable.';
  if (direct === pneumatube) return 'The rounded times were the same.';
  return pneumatube < direct
    ? 'Pneumatube finished sooner on average.'
    : 'Pneumatube took longer on average.';
}

function metricRows(metric, run, top, questions) {
  const block = make('div', 'metric');
  block.append(make('h4', '', metric.title));
  const direct = run.direct?.[metric.key];
  const pneumatube = run.pneumatube?.[metric.key];
  const best = hasMetric(direct) && hasMetric(pneumatube) && direct !== pneumatube
    ? metric.best(direct, pneumatube)
    : null;
  for (const [way, label] of WAYS) {
    const value = run[way]?.[metric.key];
    const row = make('div', `way ${way}`);
    const available = hasMetric(value);
    const track = make('div', available ? 'track' : '');
    let text = 'Unavailable';
    if (available) {
      text = metric.key === 'right' ? `${value} of ${questions}` : value.toLocaleString('en-US');
      if (value > 0 && top > 0) {
        const bar = make('div', 'bar');
        bar.style.width = `${(value / top) * 100}%`;
        track.append(bar);
      }
    }
    row.append(make('span', '', label), track, make('span', available && value === best ? 'value better' : 'value', text));
    block.append(row);
  }
  return block;
}

function resultPanel(run, tops, questions) {
  const { direct, pneumatube } = run;
  const tokens = tokenPhrase(direct?.tokens, pneumatube?.tokens);
  const panel = make('article', 'panel');
  panel.append(
    make('p', 'tools', `${run.tools} tools connected`),
    make('h3', 'verdict', tokens === null
      ? 'Input token comparison unavailable'
      : `With Pneumatube, the model used ${tokens} input tokens`),
    make('p', 'verdict-detail', timePhrase(direct?.seconds, pneumatube?.seconds)),
    ...METRICS.map((metric) => metricRows(metric, run, tops[metric.key], questions)),
  );
  return panel;
}

function showModel(model, questions) {
  // One scale per measure across both panels, so a bar on the left compares with one on the right.
  const top = (key) => Math.max(0, ...model.runs.flatMap((run) => WAYS.map(([way]) => run[way]?.[key])).filter(hasMetric));
  const tops = { tokens: top('tokens'), seconds: top('seconds'), right: questions };
  byId('result-panels').replaceChildren(...model.runs.map((run) => resultPanel(run, tops, questions)));
  byId('result-setup').textContent = [`${model.name}.`, model.setup, model.note].filter(Boolean).join(' ');
}

function startResults({ models, questions }) {
  const buttons = models.map((model) => {
    const button = make('button', '', model.name);
    button.type = 'button';
    button.addEventListener('click', () => {
      press(buttons, button);
      showModel(model, questions);
    });
    return button;
  });
  byId('model-choices').append(...buttons);
  press(buttons, buttons[0]);
  showModel(models[0], questions);
  byId('results-view').hidden = false;
}

// Script example and copy buttons.

function startLanguages() {
  const buttons = all('[data-language]');
  const show = (chosen) => {
    press(buttons, chosen);
    for (const button of buttons) byId(`code-${button.dataset.language}`).hidden = button !== chosen;
  };
  for (const button of buttons) button.addEventListener('click', () => show(button));
  show(buttons[0]);
  byId('language').hidden = false;
}

const COPY_LABEL_MS = 2000;

function startCopy() {
  for (const button of all('[data-copy]')) {
    const source = byId(button.dataset.copy);
    button.hidden = false;
    button.addEventListener('click', async () => {
      let copied = true;
      try {
        await navigator.clipboard.writeText(source.textContent);
      } catch {
        // The browser refused clipboard access, so select the command for a manual copy.
        getSelection().selectAllChildren(source);
        copied = false;
      }
      button.textContent = copied ? 'Copied' : 'Selected';
      byId('copy-status').textContent = copied ? 'Command copied.' : 'Command selected. Copy it with your keyboard.';
      setTimeout(() => { button.textContent = 'Copy'; }, COPY_LABEL_MS);
    });
  }
}

// The film. The markup is the finished picture; the draw functions set any earlier moment.
// Times are seconds from the start. Distances are units of the drawings' 400-wide view box.

const FILM = {
  end: 7.8,
  descriptions: 0.4,
  scriptWritten: 1.1,
  scriptSent: 1.6,
  stationWakes: 2.1,
  directReplies: { start: 1.5, every: 0.5, fall: 1 },
  scriptReplies: { start: 2.4, every: 0.3, fall: 0.9 },
  answerSent: 5.4,
  answerLands: 6,
  labels: 6.3,
  still: 7.2,
};
const CAPTIONS = [
  [0, 'Same tools, same question: who owns each open item?'],
  [FILM.directReplies.start, 'In this example, each direct reply lands in front of the model.'],
  [3.6, 'With Pneumatube, the tool replies stay with the script.'],
  [FILM.answerSent, 'The model gets the result, logs, call summaries and any error.'],
];
const TUBE_X = (index) => 46 + 44 * index;
const CENTRE_X = 200;
const Y = { socket: 32, station: 76, stationExit: 88, vessel: 130 };

const progress = (time, start, length) => Math.min(1, Math.max(0, (time - start) / length));
const easeOut = (p) => 1 - (1 - p) ** 3;
const easeInOut = (p) => p * p * (3 - 2 * p);

function appear(element, p) {
  // Reveal labeled strips at full contrast while they slide in.
  element.style.opacity = element.querySelector('text') ? Number(p > 0) : p;
  element.setAttribute('transform', `translate(0 ${(1 - easeOut(p)) * -10})`);
}

function travel(carrier, x, from, to, p) {
  carrier.style.opacity = p > 0 && p < 1 ? 1 : 0;
  carrier.setAttribute('transform', `translate(${x} ${from + (to - from) * easeInOut(p)})`);
}

function sendReplies(svg, time, plan, target) {
  const sockets = all('.socket', svg);
  const still = progress(time, FILM.still, 0.5);
  all('.reply', svg).forEach((carrier, index) => {
    const start = plan.start + index * plan.every;
    sockets[index].classList.toggle('on', time >= start - 0.25 && time < start + 0.35);
    if (still === 0) {
      travel(carrier, TUBE_X(index), Y.socket, target, progress(time, start, plan.fall));
      return;
    }
    // The film ends on the picture the page ships with: replies stopped part-way down their tubes.
    carrier.setAttribute('transform', carrier.dataset.still);
    carrier.style.opacity = still;
  });
}

function drawDirect(svg, time) {
  const plan = FILM.directReplies;
  appear(svg.querySelector('.base'), progress(time, FILM.descriptions, 0.4));
  sendReplies(svg, time, plan, Y.vessel);
  all('.strip:not(.base)', svg).forEach((strip, index) => {
    appear(strip, progress(time, plan.start + index * plan.every + plan.fall, 0.25));
  });
  svg.querySelector('.tag').style.opacity = Number(time >= FILM.labels);
}

function drawScripted(svg, time) {
  appear(svg.querySelector('.found'), progress(time, FILM.descriptions, 0.4));
  appear(svg.querySelector('.strip.script'), progress(time, FILM.scriptWritten, 0.4));
  travel(svg.querySelector('.script-up'), CENTRE_X, Y.vessel, Y.stationExit, progress(time, FILM.scriptSent, 0.6));
  svg.querySelector('.station').classList.toggle('waiting', time < FILM.stationWakes);
  sendReplies(svg, time, FILM.scriptReplies, Y.station);
  travel(svg.querySelector('.answer-down'), CENTRE_X, Y.stationExit, Y.vessel, progress(time, FILM.answerSent, 0.7));
  appear(svg.querySelector('.strip.answer'), progress(time, FILM.answerLands, 0.3));
  svg.querySelector('.room').style.opacity = Number(time >= FILM.labels);
}

function startFilm() {
  const film = byId('film');
  const [direct, scripted] = all('.lane svg', film);
  const caption = byId('film-caption');
  const control = byId('film-control');
  const captions = [...CAPTIONS, [FILM.still, caption.textContent]];
  for (const carrier of all('.reply', film)) carrier.dataset.still = carrier.getAttribute('transform');
  let time = 0;
  let last = null;
  let playing = false;

  const draw = () => {
    drawDirect(direct, time);
    drawScripted(scripted, time);
    const line = captions.filter(([start]) => time >= start).pop()[1];
    if (caption.textContent !== line) caption.textContent = line;
  };
  const step = (now) => {
    if (!playing) return;
    // A hidden tab stops drawing; the cap keeps the film from jumping ahead when it returns.
    if (last !== null) time = Math.min(FILM.end, time + Math.min(0.1, (now - last) / 1000));
    last = now;
    draw();
    if (time < FILM.end) requestAnimationFrame(step);
    else setPlaying(false);
  };
  const setPlaying = (next) => {
    playing = next;
    last = null;
    control.textContent = playing ? 'Pause' : 'Play';
    control.setAttribute('aria-label', `${control.textContent} the illustration`);
    if (playing) requestAnimationFrame(step);
  };

  control.hidden = false;
  control.addEventListener('click', () => {
    if (!playing && time >= FILM.end) time = 0;
    setPlaying(!playing);
  });
  setPlaying(false);

  // With reduced motion the finished picture stays until the reader presses Play.
  if (matchMedia('(prefers-reduced-motion: reduce)').matches) return;
  draw();
  const watcher = new IntersectionObserver(([entry]) => {
    if (!entry.isIntersecting) return;
    watcher.disconnect();
    if (time === 0 && !playing) setPlaying(true);
  }, { threshold: 0.25 });
  watcher.observe(film);
}

startResults(window.PNEUMATUBE_RESULTS);
startLanguages();
startCopy();
startFilm();
