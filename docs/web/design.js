(() => {
    const motion = window.matchMedia("(prefers-reduced-motion: reduce)");
    for (const figure of document.querySelectorAll(".explainer")) {
        const steps = Array.from(figure.querySelectorAll(".animation-steps li"));
        const buttons = steps.map(step => step.querySelector("button"));
        const toggle = figure.querySelector("[data-play]");
        const status = figure.querySelector(".animation-status");
        let current = 0;
        let playing = !motion.matches;
        let visible = true;
        let timer;

        function schedule() {
            window.clearTimeout(timer);
            const running = playing && visible && !document.hidden;
            figure.classList.toggle("is-paused", !running);
            if (running) {
                timer = window.setTimeout(() => {
                    current = (current + 1) % steps.length;
                    render();
                }, 3400);
            }
        }

        function render() {
            steps.forEach((step, index) => {
                step.classList.toggle("is-current", index === current);
                buttons[index].setAttribute("aria-pressed", String(index === current));
            });
            for (const element of figure.querySelectorAll("[data-phase]")) {
                const phases = element.dataset.phase.split(" ").map(Number);
                element.classList.toggle("is-current", phases.includes(current));
                element.classList.toggle("is-complete", Math.max(...phases) < current);
            }
            toggle.textContent = playing ? "Pause animation" : "Play animation";
            toggle.setAttribute("aria-pressed", String(playing));
            status.textContent = `STEP ${current + 1} / ${steps.length} · ${playing ? "PLAYING" : "PAUSED"}`;
            schedule();
        }

        buttons.forEach((button, index) => {
            button.addEventListener("click", () => {
                current = index;
                playing = false;
                render();
            });
        });
        toggle.addEventListener("click", () => {
            playing = !playing;
            render();
        });
        figure.querySelector("[data-replay]").addEventListener("click", () => {
            current = 0;
            playing = !motion.matches;
            render();
        });
        motion.addEventListener("change", () => {
            playing = !motion.matches;
            render();
        });
        document.addEventListener("visibilitychange", schedule);
        if ("IntersectionObserver" in window) {
            new IntersectionObserver(entries => {
                visible = entries[0].isIntersecting;
                schedule();
            }, { threshold: 0.15 }).observe(figure);
        }
        figure.classList.add("ready");
        render();
    }
})();
