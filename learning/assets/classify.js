// 逐条判定组件：给一组场景，每条从同一组选项里选一个，点完立即显示对错和理由。
// 适合"断电后这批数据在不在""这个调用保证到哪一层"这类同一维度的批量判断。
// 用法：
// <div class="classify" data-options='["一定还在","可能丢失"]'>
//   <div class="item" data-answer="1" data-why="理由，答完显示">场景描述（可含 HTML）</div>
//   ...
// </div>
// data-answer 是正确选项在 data-options 里的下标（从 0 开始）。
// 每个组件下方显示"首次判定：对 x / 已答 y / 共 n"，只按每条的第一次点击计分。
(function () {
  /** 挂载一个判定组件：为每个场景生成选项按钮，并绑定即时反馈。 */
  function mount(root) {
    const options = JSON.parse(root.dataset.options);
    const items = Array.from(root.querySelectorAll(".item"));
    const score = document.createElement("div");
    score.className = "classify-score";
    root.append(score);
    let answered = 0, correct = 0;

    /** 刷新本组件的计分行。 */
    function render() {
      score.textContent = `首次判定：对 ${correct} / 已答 ${answered} / 共 ${items.length}`;
    }

    items.forEach((item) => {
      const answer = Number(item.dataset.answer);
      // 场景原文包进 .text，下面追加按钮行和理由行
      const text = document.createElement("div");
      text.className = "text";
      text.innerHTML = item.innerHTML;
      item.innerHTML = "";
      item.append(text);

      const row = document.createElement("div");
      row.className = "choices";
      const why = document.createElement("div");
      why.className = "why";
      why.hidden = true;
      why.innerHTML = item.dataset.why || "";
      let first = true;

      options.forEach((label, i) => {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.textContent = label;
        btn.addEventListener("click", () => {
          const ok = i === answer;
          if (first) {
            answered++;
            if (ok) correct++;
            first = false;
            render();
          }
          btn.classList.add(ok ? "correct" : "wrong");
          btn.disabled = true;
          // 答对才锁住整行并给出理由；答错只禁用这一个按钮，让用户再想一次
          if (ok) {
            row.querySelectorAll("button").forEach((b) => (b.disabled = true));
            why.hidden = false;
          }
        });
        row.append(btn);
      });
      item.append(row, why);
    });
    render();
  }

  function init() {
    document.querySelectorAll(".classify[data-options]").forEach(mount);
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();
