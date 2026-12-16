from harnest.agent import Agent
from harnest.model import LiteLLMModel

root_agent = Agent(name="customer_support_agent", history="session", model=LiteLLMModel.from_openai_environment())
