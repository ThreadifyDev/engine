from harnest.agent import Agent
from harnest.lib.ai_gateway import configured_model
from harnest.lib.native import hook
from harnest.skills import DecisionSkillSelector


root_agent = Agent(
    name="threadify_agent",
    history="session",
    instruction=hook("instructions"),
    model=configured_model(),
    # An explicit $skill fills the selection for this turn. Other requests
    # retain normal catalog discovery through list_skills and load_skill.
    skill_selection=DecisionSkillSelector(max_skills=1),
    description=(
        "The universal Threadify agent. Maps business processes in chat, drafts "
        "rulebooks and entity profiles for review, and investigates "
        "authenticated execution data."
    ),
)
