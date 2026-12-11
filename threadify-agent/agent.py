from harnest.agent import Agent
from harnest.lib.ai_gateway import configured_model


root_agent = Agent(
    name="threadify_agent",
    history="session",
    model=configured_model(),
    description=(
        "The universal Threadify workspace agent. Coordinates parallel process "
        "analysis and resource specialists, designs business processes, and "
        "investigates authenticated execution data."
    ),
)
